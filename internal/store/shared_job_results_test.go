package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedExamHistoryForJob_UsesExplicitExecutionAssociation(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "shared-source")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("shared", 443)})
	if err != nil {
		t.Fatal(err)
	}
	nodeID := nodes[0].ID
	base := time.Now().UTC().Add(-time.Hour)
	parents := make([]*jobs.Record, 3)
	for i, owner := range []int64{7, 8, 9} {
		id, err := s.Jobs().InsertForUser(owner, "exam", nodeID, nil)
		if err != nil {
			t.Fatal(err)
		}
		created := base.Add(time.Duration(i*4) * time.Second)
		if _, err := s.db.Exec(`UPDATE jobs SET created_at=?,updated_at=? WHERE id=?`, created, base.Add(time.Minute), id); err != nil {
			t.Fatal(err)
		}
		parents[i], err = s.Jobs().GetByUser(owner, id)
		if err != nil || parents[i] == nil {
			t.Fatalf("load parent: %+v %v", parents[i], err)
		}
	}
	params, err := json.Marshal(detection.ProbeRequest{NodeID: nodeID, Kind: "exam", OptionsVersion: "exam-v1"})
	if err != nil {
		t.Fatal(err)
	}
	executionID, err := s.Jobs().InsertScoped(jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 7, ParentJobID: parents[0].ID}, 0, "shared_probe", nodeID+"/exam/exam-v1", params)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Jobs().AttachRequest(executionID, jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 8, ParentJobID: parents[1].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE jobs SET created_at=?,updated_at=?,status='done' WHERE id=?`, base.Add(time.Second), base.Add(10*time.Second), executionID); err != nil {
		t.Fatal(err)
	}
	for _, measurement := range []struct {
		started       time.Duration
		kind, version string
		score         int
	}{
		{2 * time.Second, "exam", "exam-v1", 77},
		{3 * time.Second, "exam", "exam-v2", 88},
		{4 * time.Second, "exam_stability", "exam-v1", 89},
		{20 * time.Second, "exam", "exam-v1", 99},
	} {
		report := detection.ExamReport{StartedAt: base.Add(measurement.started), CheckedAt: base.Add(measurement.started + time.Second), ProbeKind: measurement.kind, OptionsVersion: measurement.version, Stability: &detection.StabilityMetrics{Score: measurement.score}}
		if err := s.SaveExamHistoryWithJobForUser(7, nodeID, report, parents[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	for i, parent := range parents[:2] {
		entry, err := s.SharedExamHistoryForJob(parent, nodeID)
		if err != nil || entry == nil || entry.Report.Stability.Score != 77 {
			t.Fatalf("requester %d result=%+v err=%v", i, entry, err)
		}
		if entry.JobID != 0 || !entry.CreatedAt.Equal(base.Add(2*time.Second)) {
			t.Fatalf("public report exposed parent or changed execution time: %+v", entry)
		}
	}
	if !parents[1].CreatedAt.After(base.Add(2 * time.Second)) {
		t.Fatal("fixture did not attach after execution began")
	}
	entry, err := s.SharedExamHistoryForJob(parents[2], nodeID)
	if err != nil || entry != nil {
		t.Fatalf("unattached parent consumed another execution: %+v %v", entry, err)
	}
	public, err := s.LatestExamHistoryForUser(9, nodeID)
	if err != nil || public == nil || public.JobID != 0 {
		t.Fatalf("shared history exposed private parent: %+v %v", public, err)
	}
	for _, status := range []jobs.Status{jobs.StatusQueued, jobs.StatusRunning, jobs.StatusFailed, jobs.StatusCancelled, jobs.StatusInterrupted} {
		if _, err := s.db.Exec(`UPDATE jobs SET status=? WHERE id=?`, status, executionID); err != nil {
			t.Fatal(err)
		}
		entry, err := s.SharedExamHistoryForJob(parents[0], nodeID)
		if err != nil || entry != nil {
			t.Fatalf("non-successful %s execution returned a report: %+v %v", status, entry, err)
		}
	}
}

func TestSharedExamHistoryForJob_RequiresParentAndSharedIdentity(t *testing.T) {
	s := newTestStore(t)
	for _, parent := range []*jobs.Record{nil, {ID: 0}, {ID: 42}} {
		for _, key := range []string{"", "example.com:443", "node_missing"} {
			entry, err := s.SharedExamHistoryForJob(parent, key)
			if err != nil || entry != nil {
				t.Fatalf("unassociated result=%+v err=%v", entry, err)
			}
		}
	}
}
