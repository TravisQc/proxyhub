package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

type cancelRefreshRecorder struct {
	NodeSource
	owners []int64
}

func (r *cancelRefreshRecorder) CancelRefreshForUser(owner int64, key string) bool {
	r.owners = append(r.owners, owner)
	return true
}

func TestHandleCancelJob_AmbiguousOwners(t *testing.T) {
	srv, st := newTestServer(t, nil)
	nodes := &cancelRefreshRecorder{NodeSource: srv.nodes}
	srv.nodes = nodes
	admin := UserScope{UserID: 7, Role: store.RoleSuperAdmin}
	request := func(scope UserScope, wantStatus int, wantOwners ...int64) {
		t.Helper()
		nodes.owners = nil
		req := scopedRequest(http.MethodPost, "/api/jobs/refresh/all/cancel", scope)
		req.SetPathValue("kind", "refresh")
		req.SetPathValue("key", "all")
		w := httptest.NewRecorder()
		srv.handleCancelJob(w, req)
		if w.Code != wantStatus || !slices.Equal(nodes.owners, wantOwners) {
			t.Fatalf("status=%d cancelled=%v, want status=%d cancelled=%v", w.Code, nodes.owners, wantStatus, wantOwners)
		}
	}

	// 无持久化行时仍允许超管尝试取消纯内存的全局任务。
	request(admin, http.StatusOK, 0)
	if _, err := st.Jobs().InsertForUser(7, "refresh", "all", nil); err != nil {
		t.Fatal(err)
	}
	second, err := st.Jobs().InsertForUser(8, "refresh", "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	// 同 kind/key 并行:全局视角不得猜测目标,指定用户视角仍可定向取消。
	request(admin, http.StatusConflict)
	request(UserScope{UserID: 7, Role: store.RoleSuperAdmin, ActingUserID: 8}, http.StatusOK, 8)
	if err := st.Jobs().Finish(second, jobs.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	request(admin, http.StatusOK, 7)
}

// 超管全局视角的查询范围是 0,但任务实际运行在属主分片,不能用 0 或请求者 ID 代替。
func TestHandleCancelJob_DetectionOwner(t *testing.T) {
	admin := UserScope{UserID: 7, Role: store.RoleSuperAdmin}
	member := UserScope{UserID: 8, Role: store.RoleUser}
	for _, tc := range []struct {
		kind   string
		owner  int64
		caller UserScope
	}{
		{"batch_exam", admin.UserID, admin},
		{"batch_stability", member.UserID, admin},
		{"batch_speedtest", admin.UserID, admin},
		{"exam", member.UserID, member},
		{"exam_stability", member.UserID, admin},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			node := speedtestNode()
			nodes := []*subscription.Node{node}
			srv, st := newTestServer(t, nodes)
			js := st.Jobs()
			keys := []string{node.NodeKey()}
			run := func(ctx context.Context, _ *subscription.Node, _ func(detection.ExamEvent)) detection.ExamReport {
				<-ctx.Done()
				return detection.ExamReport{}
			}
			var key string
			var err error
			var cancel func(int64, string) bool
			switch tc.kind {
			case "batch_exam":
				srv.batchExamJobs = detection.NewBatchExamJobManager(run, nil, nil, detection.WithBatchExamJobStore(js))
				key, err = srv.batchExamJobs.StartFor(tc.owner, keys, nodes, "selected", "")
				cancel = srv.batchExamJobs.CancelFor
			case "batch_stability":
				srv.batchStabilityJobs = detection.NewBatchStabilityJobManager(run, nil, detection.WithBatchStabilityJobStore(js))
				key, err = srv.batchStabilityJobs.StartFor(tc.owner, keys, nodes, "selected")
				cancel = srv.batchStabilityJobs.CancelFor
			case "batch_speedtest":
				srv.speedtestJobs = detection.NewBatchSpeedtestJobManager(func(ctx context.Context, _ *subscription.Node) detection.TestResult {
					<-ctx.Done()
					return detection.TestResult{}
				}, nil, detection.WithBatchSpeedtestJobStore(js))
				key, err = srv.speedtestJobs.StartFor(tc.owner, keys, nodes, "selected")
				cancel = srv.speedtestJobs.CancelFor
			case "exam", "exam_stability":
				mgr := detection.NewExamJobManager(run, nil, detection.WithExamKindName(tc.kind), detection.WithExamJobStore(js))
				if tc.kind == "exam" {
					srv.examJobs = mgr
				} else {
					srv.stabilityExamJobs = mgr
				}
				key = node.NodeKey()
				mgr.OpenFor(tc.owner, key, node).Close()
				cancel = mgr.CancelFor
			}
			if err != nil {
				t.Fatal(err)
			}
			defer cancel(tc.owner, key)
			request := func(scope UserScope, want int) {
				t.Helper()
				req := scopedRequest(http.MethodPost, "/api/jobs/"+tc.kind+"/"+key+"/cancel", scope)
				req.SetPathValue("kind", tc.kind)
				req.SetPathValue("key", key)
				w := httptest.NewRecorder()
				srv.handleCancelJob(w, req)
				if w.Code != want {
					t.Fatalf("caller %+v: status = %d, want %d; body=%s", scope, w.Code, want, w.Body.String())
				}
			}
			request(UserScope{UserID: 9, Role: store.RoleUser}, http.StatusConflict)
			request(tc.caller, http.StatusOK)
			waitJobTerminal(t, st, tc.kind, key)
			recs, err := js.LoadAllByUser(tc.owner)
			if err != nil || len(recs) != 1 || recs[0].Status != jobs.StatusCancelled {
				t.Fatalf("want cancelled job for owner %d, got %+v, err=%v", tc.owner, recs, err)
			}
		})
	}
}
