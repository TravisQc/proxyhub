package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedNodeFactsIdempotentSequentialPublishing(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "来源")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443), sharedFixtureNode("其他", 444)})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	id := nodes[0].ID
	for i := 0; i < 3; i++ {
		// Equal instants from different zones and distinct completion times are
		// still the same execution. The original published fact stays immutable.
		if err := s.SaveSharedNodeFact(id, "test:real", "v1", at.In(time.FixedZone("source", i*3600)), at.Add(time.Duration(i)*time.Second), map[string]int{"latency": 10 + i}); err != nil {
			t.Fatal(err)
		}
	}
	facts, err := s.SharedNodeFacts(id, "test:real", "v1")
	if err != nil || len(facts) != 1 {
		t.Fatalf("duplicate facts=%d err=%v", len(facts), err)
	}
	var payload map[string]int
	if err := json.Unmarshal(facts[0].Result, &payload); err != nil || payload["latency"] != 10 {
		t.Fatalf("duplicate changed original fact: %s err=%v", facts[0].Result, err)
	}
	for _, tc := range []struct {
		nodeID, kind, version string
		at                    time.Time
	}{
		{id, "test:real", "v2", at},
		{id, "test:health", "v1", at},
		{id, "test:real", "v1", at.Add(time.Nanosecond)},
		{nodes[1].ID, "test:real", "v1", at},
	} {
		if err := s.SaveSharedNodeFact(tc.nodeID, tc.kind, tc.version, tc.at, tc.at, map[string]int{"latency": 20}); err != nil {
			t.Fatal(err)
		}
	}
	facts, err = s.SharedNodeFacts(id, "", "")
	if err != nil || len(facts) != 4 {
		t.Fatalf("distinct kind/version/time history lost: facts=%d err=%v", len(facts), err)
	}
	other, err := s.SharedNodeFacts(nodes[1].ID, "", "")
	if err != nil || len(other) != 1 {
		t.Fatalf("other node fact lost: facts=%d err=%v", len(other), err)
	}
}

func TestSharedNodeFactsIdempotentConcurrentPublishing(t *testing.T) {
	for _, kind := range []string{"single", "exam", "availability"} {
		t.Run(kind, func(t *testing.T) {
			s := newTestStore(t)
			a, err := s.CreateManualAirportForUser(7, "来源")
			if err != nil {
				t.Fatal(err)
			}
			nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
			if err != nil {
				t.Fatal(err)
			}
			id, at := nodes[0].ID, time.Now().UTC()
			publish := func(userID int64) error {
				switch kind {
				case "single":
					return s.SaveTestResultForUser(userID, id, "private-name", "private-source", detection.TestResult{Mode: "real", StartedAt: at, CheckedAt: at.Add(time.Second), OptionsVersion: "concurrent-v1", Available: true, Latency: 15})
				case "exam":
					return s.SaveExamHistoryWithJobForUser(userID, id, detection.ExamReport{StartedAt: at, CheckedAt: at.Add(time.Second), OptionsVersion: "concurrent-v1"}, userID+100)
				default:
					n := *nodes[0]
					n.Available, n.Latency, n.DetectionKind, n.DetectionLastCheck = true, 15, subscription.DetectionKindReal, at
					return s.SaveSharedNodeDetectionResult(&n, "real", "concurrent-v1", at)
				}
			}
			const publishers = 16
			start, results := make(chan struct{}), make(chan error, publishers)
			for i := 0; i < publishers; i++ {
				go func(userID int64) {
					<-start
					results <- publish(userID)
				}(int64(i))
			}
			close(start)
			for i := 0; i < publishers; i++ {
				if err := <-results; err != nil {
					t.Errorf("concurrent publication: %v", err)
				}
			}
			if err := publish(99); err != nil {
				t.Fatal(err)
			}
			facts, err := s.SharedNodeFacts(id, "", "concurrent-v1")
			if err != nil || len(facts) != 1 {
				t.Fatalf("same execution published repeatedly: facts=%d err=%v", len(facts), err)
			}
		})
	}
}

func TestSharedNodeRegionUsesLatestValidExecutionAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regions.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateManualAirportForUser(7, "来源")
	input := sharedFixtureNode("公共", 443)
	input.Region = "HK"
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{input})
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	now := time.Now().UTC()
	for _, tc := range []struct {
		country string
		at      time.Time
	}{{"JP", now}, {"US", now.Add(-time.Minute)}, {"", now.Add(time.Minute)}} {
		report := detection.ExamReport{StartedAt: tc.at, CheckedAt: now.Add(2 * time.Minute), OptionsVersion: "egress-v1", Egress: &detection.EgressMetrics{IPv4: &detection.EgressIPv4{CountryCode: tc.country}}}
		if err := s.SaveExamHistoryWithJobForUser(7, id, report, 42); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetNodeRegionOverrideForUser(7, id, "SG"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n, err := s.GetSharedNode(id)
	if err != nil || n.Region != "JP" {
		t.Fatalf("public region %#v %v", n, err)
	}
	private, err := s.ListNodeOverridesForUser(7)
	if err != nil || private[id].Region != "SG" {
		t.Fatalf("private region changed %#v %v", private, err)
	}
	other, err := s.ListNodeOverridesForUser(8)
	if err != nil || len(other) != 0 {
		t.Fatalf("private region crossed users %#v %v", other, err)
	}
}

func TestSharedNodeFactsLateCompletionAndWithdrawal(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "机场")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
	if err != nil {
		t.Fatal(err)
	}
	n := nodes[0]
	newer := time.Now().UTC()
	older := newer.Add(-time.Minute)
	n.Available, n.Latency, n.DetectionKind = true, 12, subscription.DetectionKindReal
	if err := s.SaveSharedNodeDetectionResult(n, "real", "config-v2", newer); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSharedNodeDisabled(n.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAirport(a.ID); err != nil {
		t.Fatal(err)
	}
	n.Available, n.Latency = false, 999
	if err := s.SaveSharedNodeDetectionResult(n, "real", "config-v1", older); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSharedNode(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stale || !got.GlobalDisabled || !got.Available || got.Latency != 12 {
		t.Fatalf("late result changed latest/source/admin state: %#v", got)
	}
	facts, err := s.SharedNodeFacts(n.ID, "availability:real", "config-v1")
	if err != nil || len(facts) != 1 {
		t.Fatalf("versioned old history missing: %d %v", len(facts), err)
	}
}

func TestSharedNodeFactsCrossUserAndPrivateHistory(t *testing.T) {
	s := newTestStore(t)
	a, _ := s.CreateManualAirportForUser(7, "机场")
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	if err := s.SaveTestResultForUser(7, id, "私有名称", "私有来源", detection.TestResult{Mode: "real", Available: true, Latency: 15}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTestResultForUser(7, "example.com:443", "私有名称", "私有来源", detection.TestResult{Mode: "real", Latency: 999}); err != nil {
		t.Fatal(err)
	}
	views, err := s.GetLatestDetectionResultsForUser(8, []string{id, "example.com:443"})
	if err != nil {
		t.Fatal(err)
	}
	if len(views[id]) != 1 || views[id][0].Latency != 15 || len(views["example.com:443"]) != 0 {
		t.Fatalf("shared/private facts: %#v", views)
	}
	if err := s.ReplaceNodeTagsForUser(7, id, []string{"stable-good"}); err != nil {
		t.Fatal(err)
	}
	tags, err := s.ListNodeTagsForUser(8, []string{id})
	if err != nil || len(tags[id]) != 1 {
		t.Fatal("tags not shared", err)
	}
	if err := s.SaveExamHistoryWithJobForUser(7, id, detection.ExamReport{}, 42); err != nil {
		t.Fatal(err)
	}
	exam, err := s.LatestExamHistoryForUser(8, id)
	if err != nil || exam == nil || exam.JobID != 0 {
		t.Fatal("exam not shared or private job id leaked", err)
	}
	if err := s.DeleteUserCascade(7); err != nil {
		t.Fatal(err)
	}
	exam, err = s.LatestExamHistoryForUser(8, id)
	if err != nil || exam == nil {
		t.Fatal("shared history deleted with contributor", err)
	}
}

func TestSharedNodeFactsUseExecutionTimeAndOmitPrivateJob(t *testing.T) {
	s := newTestStore(t)
	a, _ := s.CreateManualAirportForUser(7, "来源")
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	now := time.Now().UTC()
	newer := detection.TestResult{Mode: "real", Available: true, Latency: 10, StartedAt: now, CheckedAt: now.Add(time.Second), OptionsVersion: "v2"}
	older := detection.TestResult{Mode: "real", Latency: 999, StartedAt: now.Add(-time.Minute), CheckedAt: now.Add(2 * time.Second), OptionsVersion: "v1"}
	if err := s.SaveTestResultForUser(7, id, "private", "private", newer); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTestResultForUser(8, id, "private", "private", older); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTestResultForUser(8, id, "private", "private", detection.TestResult{Mode: "real", OptionsVersion: "v2", Error: "queue full", Retryable: true}); err != nil {
		t.Fatal(err)
	}
	unstarted, err := s.GetSharedNode(id)
	if err != nil {
		t.Fatal(err)
	}
	unstarted.Latency, unstarted.DetectionKind = 777, subscription.DetectionKindReal
	if err := s.SaveSharedNodeDetectionResult(unstarted, "real", "unstarted-v3", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if facts, err := s.SharedNodeFacts(id, "availability:real", "unstarted-v3"); err != nil || len(facts) != 0 {
		t.Fatalf("unstarted detection became fact: %#v %v", facts, err)
	}
	if err := s.RecordHealth([]HealthRecord{{NodeKey: id, LatencyMS: 888}}); err != nil {
		t.Fatal(err)
	}
	views, err := s.GetLatestDetectionResultsForUser(9, []string{id})
	if err != nil || len(views[id]) != 1 || views[id][0].Latency != 10 || !views[id][0].CheckedAt.Equal(now) {
		t.Fatalf("latest view %+v %v", views, err)
	}
	report := detection.ExamReport{StartedAt: now, CheckedAt: now.Add(time.Second), OptionsVersion: "exam-v2"}
	if err := s.SaveExamHistoryWithJobForUser(7, id, report, 12345); err != nil {
		t.Fatal(err)
	}
	entries, err := s.sharedExamEntries(id, false)
	if err != nil || len(entries) != 1 || entries[0].JobID != 0 || !entries[0].CreatedAt.Equal(now) {
		t.Fatalf("public exam %+v %v", entries, err)
	}
	exact, err := s.ExamHistoryByJobForUser(9, id, 12345)
	if err != nil || exact != nil {
		t.Fatal("private parent job lookup exposed shared association", err)
	}
	facts, err := s.SharedNodeFacts(id, "exam", "exam-v2")
	if err != nil || len(facts) != 1 || !facts[0].EffectiveAt.Equal(now) {
		t.Fatalf("exam version/time %+v %v", facts, err)
	}
}
