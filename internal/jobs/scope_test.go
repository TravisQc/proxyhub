package jobs_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/jobs"
)

func TestScopeSharedAttributionAndPrivateIsolation(t *testing.T) {
	js := openStore(t).Jobs()
	manager := jobs.NewManager(js)
	kind := newTestKind("scope_probe", false)
	kind.block = make(chan struct{})
	manager.Register(kind)
	requestA := jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 7, ParentJobID: 11}
	requestB := jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 8, ParentJobID: 12}
	a, err := manager.OpenScoped(requestA, 7, kind.Name(), "node", json.RawMessage(`{"node_id":"example-node"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := manager.OpenScoped(requestB, 8, kind.Name(), "node", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	private, err := manager.OpenFor(7, kind.Name(), "node", json.RawMessage(`{"endpoint":"private"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	records, err := js.LoadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("expected one shared and one private execution: %d", len(records))
	}
	var sharedID int64
	for _, record := range records {
		if record.Scope == jobs.ScopeShared {
			sharedID = record.ID
			if record.UserID != 0 || record.ActorUserID != 7 {
				t.Fatalf("shared execution owner/actor=%+v", record)
			}
		}
	}
	requests, err := js.Requests(sharedID)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].ActorUserID != 7 || requests[1].ActorUserID != 8 {
		t.Fatalf("attribution=%+v", requests)
	}
	for _, actor := range []int64{0, 7, 8, 9} {
		flags, err := js.AttachmentFlags(actor)
		if err != nil {
			t.Fatal(err)
		}
		wantCount := 0
		if actor == 8 {
			wantCount = 1
		}
		if len(flags) != wantCount || flags[sharedID] != (actor == 8) {
			t.Fatalf("actor %d attachments=%+v", actor, flags)
		}
	}
	visible, err := js.LoadAllByUser(8)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible) != 1 || visible[0].Scope != jobs.ScopeShared {
		t.Fatalf("private job leaked: %+v", visible)
	}
	a.Close()
	b.Close()
	if manager.CancelFor(0, kind.Name(), "node") {
		t.Fatal("private cancellation reached shared scope")
	}
	if !manager.CancelShared(kind.Name(), "node") {
		t.Fatal("shared cancel did not find execution")
	}
	waitStatus(t, js, sharedID, jobs.StatusCancelled)
	if !manager.CancelFor(7, kind.Name(), "node") {
		t.Fatal("private job did not retain independent cancellation")
	}
}

func TestScopeRestartInterruptsSharedAndPreservesPrivateOwner(t *testing.T) {
	js := openStore(t).Jobs()
	request := jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 7}
	sharedID, err := js.InsertScoped(request, 0, "scope_recover", "same", nil)
	if err != nil {
		t.Fatal(err)
	}
	privateID, err := js.InsertForUser(8, "scope_recover", "same", nil)
	if err != nil {
		t.Fatal(err)
	}
	manager := jobs.NewManager(js)
	kind := newTestKind("scope_recover", true)
	kind.block = make(chan struct{})
	manager.Register(kind)
	if err := manager.RecoverOwn(); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, js, sharedID, jobs.StatusInterrupted)
	if keys := manager.RunningKeysFor(8, kind.Name()); len(keys) != 1 {
		t.Fatalf("recovered private owner changed: %v", keys)
	}
	if !manager.CancelFor(8, kind.Name(), "same") {
		t.Fatal("recovered job cannot be cancelled by its owner")
	}
	waitStatus(t, js, privateID, jobs.StatusCancelled)
	reopened, err := manager.OpenScoped(request, 0, kind.Name(), "same", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !manager.CancelShared(kind.Name(), "same") {
		t.Fatal("interrupted shared job retained a permanent lock")
	}
}

type attributionKind struct{ received chan jobs.Request }

func (k attributionKind) Name() string    { return "scope_context" }
func (k attributionKind) Resumable() bool { return false }
func (k attributionKind) Run(ctx context.Context, _ json.RawMessage, _ string, _ func(json.RawMessage), _ func(string)) error {
	k.received <- jobs.RequestFromContext(ctx)
	return nil
}

func TestScopeExecutionContextHasActorAndParent(t *testing.T) {
	js := openStore(t).Jobs()
	kind := attributionKind{received: make(chan jobs.Request, 1)}
	manager := jobs.NewManager(js)
	manager.Register(kind)
	sub, err := manager.OpenFor(9, kind.Name(), "parent", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	select {
	case request := <-kind.received:
		if request.ActorUserID != 9 || request.ParentJobID <= 0 || request.Scope != jobs.ScopePrivate {
			t.Fatalf("context attribution=%+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("job did not run")
	}
}

func TestScopeSystemParentsRetainZeroActorAttribution(t *testing.T) {
	js := openStore(t).Jobs()
	id, err := js.InsertQueued(jobs.Request{Scope: jobs.ScopeShared, ParentJobID: 101}, 0, "shared_probe", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.AttachRequest(id, jobs.Request{Scope: jobs.ScopeShared, ParentJobID: 102}); err != nil {
		t.Fatal(err)
	}
	if err := js.AttachRequest(id, jobs.Request{Scope: jobs.ScopeShared}); err != nil {
		t.Fatal(err)
	}
	requests, err := js.Requests(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].ParentJobID != 101 || requests[1].ParentJobID != 102 || requests[0].ActorUserID != 0 || requests[1].ActorUserID != 0 {
		t.Fatalf("system parents lost or attributed to an owner: %+v", requests)
	}
}
