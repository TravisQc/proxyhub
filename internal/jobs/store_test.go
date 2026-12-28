package jobs_test

import (
	"errors"
	"testing"

	"github.com/taliove/proxyhub/internal/jobs"
)

// 全局分片 0 也是有效属主,不能在判断歧义时把它当成无记录。
func TestFindRunningOwner_GlobalAndUser(t *testing.T) {
	js := openStore(t).Jobs()
	if owner, err := js.FindRunningOwner("batch_exam", "batch_exam"); err != nil || owner != 0 {
		t.Fatalf("no rows: got owner=%d err=%v, want global fallback", owner, err)
	}
	global, err := js.Insert("batch_exam", "batch_exam", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.InsertForUser(7, "batch_exam", "batch_exam", nil); err != nil {
		t.Fatal(err)
	}
	if owner, err := js.FindRunningOwner("batch_exam", "batch_exam"); !errors.Is(err, jobs.ErrAmbiguousOwner) {
		t.Fatalf("owners 0 and 7: got owner=%d err=%v, want ErrAmbiguousOwner", owner, err)
	}
	if err := js.Finish(global, jobs.StatusDone); err != nil {
		t.Fatal(err)
	}
	if owner, err := js.FindRunningOwner("batch_exam", "batch_exam"); err != nil || owner != 7 {
		t.Fatalf("one running job: got owner=%d err=%v, want 7", owner, err)
	}
}
