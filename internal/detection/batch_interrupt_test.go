package detection_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// 重启后只有持久化的节点 key,没有内存中的活节点。不能空跑剩余节点并报 done。
func TestBatchJobs_RestartInterruptsMemoryOnlyJobs(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	js := st.Jobs()
	other, err := js.Insert("batch_detection", "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, *subscription.Node, func(detection.ExamEvent)) detection.ExamReport {
		return detection.ExamReport{}
	}
	for _, tc := range []struct {
		kind    string
		recover func() error
	}{
		{"batch_exam", detection.NewBatchExamJobManager(run, nil, nil, detection.WithBatchExamJobStore(js)).RecoverInterrupted},
		{"batch_stability", detection.NewBatchStabilityJobManager(run, nil, detection.WithBatchStabilityJobStore(js)).RecoverInterrupted},
		{"batch_speedtest", detection.NewBatchSpeedtestJobManager(nil, nil, detection.WithBatchSpeedtestJobStore(js)).RecoverInterrupted},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			params := json.RawMessage(`{"user_id":7,"node_keys":["first","second"]}`)
			done, err := js.InsertForUser(7, tc.kind, tc.kind, params)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.Finish(done, jobs.StatusDone); err != nil {
				t.Fatal(err)
			}
			running, err := js.InsertForUser(7, tc.kind, tc.kind, params)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.UpdateCursor(running, "1"); err != nil {
				t.Fatal(err)
			}
			if err := tc.recover(); err != nil {
				t.Fatal(err)
			}
			rec, err := js.GetByUser(7, running)
			if err != nil || rec == nil || rec.Status != jobs.StatusInterrupted || rec.Cursor != "1" {
				t.Errorf("want interrupted at cursor 1 on recovery, got %+v, err=%v", rec, err)
			}
			rec, err = js.GetByUser(7, done)
			if err != nil || rec == nil || rec.Status != jobs.StatusDone {
				t.Errorf("completed job changed: %+v, err=%v", rec, err)
			}
		})
	}
	if rec, err := js.Get(other); err != nil || rec == nil || rec.Status != jobs.StatusRunning {
		t.Errorf("unrelated resumable job changed: %+v, err=%v", rec, err)
	}
}
