package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedNodeConnectionRoundTripAndReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateManualAirportForUser(7, "来源")
	if err != nil {
		t.Fatal(err)
	}
	n := sharedFixtureNode("连接", 443)
	n.Network, n.TLS, n.SNI = "grpc", true, "tls.example.com"
	n.GrpcServiceName, n.GrpcAuthority = "fixture-service", "grpc.example.com"
	n.Flow, n.RealityPublicKey, n.RealityShortID, n.ClientFingerprint = "xtls-rprx-vision", "fixture-public-key", "00000000", "chrome"
	n.ShareOptions = map[string]any{"alpn": "h2", "allowInsecure": "0"}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{n})
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetSharedNode(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.GrpcServiceName != n.GrpcServiceName || got.GrpcAuthority != n.GrpcAuthority || got.Flow != n.Flow || got.RealityPublicKey != n.RealityPublicKey || got.RealityShortID != n.RealityShortID || got.ClientFingerprint != n.ClientFingerprint || got.SNI != n.SNI || !got.TLS || !reflect.DeepEqual(got.ShareOptions, n.ShareOptions) {
		t.Fatalf("connection changed: %#v", got)
	}
	changed := subscription.CloneNode(n)
	changed.GrpcServiceName = "changed-service"
	replacement, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{changed})
	if err != nil || len(replacement) != 1 || replacement[0].ID == id {
		t.Fatalf("new config identity %#v %v", replacement, err)
	}
	old, err := s.GetSharedNode(id)
	if err != nil || !old.Stale || old.LastSeen.IsZero() {
		t.Fatalf("withdrawn connection history %#v %v", old, err)
	}
	retag, err := s.ListRetagNodes()
	if err != nil || len(retag) != 2 {
		t.Fatalf("retag catalog %#v %v", retag, err)
	}
	if retag[0].UserID != 0 || retag[1].UserID != 0 || retag[0].NodeKey == retag[1].NodeKey {
		t.Fatalf("retag identity scope %#v", retag)
	}
}

func TestSharedNodeWithdrawalPreservesTagsFactsAndLastSeen(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "来源")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	before, err := s.GetSharedNode(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceNodeTagsForUser(7, id, []string{"stable-good"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSharedNodeFact(id, "test:real", "fixture-v1", time.Now(), time.Now(), map[string]any{"available": true}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAirport(a.ID); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetSharedNode(id)
	if err != nil || !after.Stale || !after.LastSeen.Equal(before.LastSeen) {
		t.Fatalf("withdrawal lost last_seen: %#v %v", after, err)
	}
	tags, err := s.ListNodeTagsForUser(8, []string{id})
	if err != nil || !reflect.DeepEqual(tags[id], []string{"stable-good"}) {
		t.Fatalf("withdrawal tags %#v %v", tags, err)
	}
	facts, err := s.SharedNodeFacts(id, "test:real", "fixture-v1")
	if err != nil || len(facts) != 1 {
		t.Fatalf("withdrawal facts %#v %v", facts, err)
	}
}

func TestSharedNodeObservationPersistsLastCheckAndFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observations.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateManualAirportForUser(7, "来源")
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共", 443)})
	if err != nil {
		t.Fatal(err)
	}
	n := nodes[0]
	now := time.Now().UTC().Truncate(time.Millisecond)
	n.LastCheck, n.DetectionLastCheck = now, now
	n.DetectionKind, n.DetectionFailReason, n.DetectionFailDetail = subscription.DetectionKindHealth, "timeout", "fixture timeout"
	if err := s.SaveSharedNodeDetectionResult(n, "quick", "fixture-v1", now); err != nil {
		t.Fatal(err)
	}
	n.BandwidthDownMbps, n.BandwidthUpMbps, n.BandwidthCheck = 12.5, 3.25, now
	if err := s.SaveSharedNodeDetectionResult(n, "bandwidth", "fixture-v1", now); err != nil {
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
	got, err := s.GetSharedNode(n.ID)
	if err != nil || !got.LastCheck.Equal(now) || got.DetectionKind != n.DetectionKind || got.DetectionFailReason != "timeout" || got.DetectionFailDetail != "fixture timeout" || got.BandwidthDownMbps != 12.5 || got.BandwidthUpMbps != 3.25 {
		t.Fatalf("persisted observation %#v %v", got, err)
	}
	got.Available, got.Latency = true, 25
	got.LastCheck, got.DetectionLastCheck = now.Add(time.Second), now.Add(time.Second)
	got.DetectionFailReason, got.DetectionFailDetail = "", ""
	if err := s.SaveSharedNodeDetectionResult(got, "quick", "fixture-v1", got.DetectionLastCheck); err != nil {
		t.Fatal(err)
	}
	success, err := s.GetSharedNode(n.ID)
	if err != nil || !success.Available || !success.LastCheck.Equal(now.Add(time.Second)) || success.DetectionFailReason != "" {
		t.Fatalf("successful health check not retained: %#v %v", success, err)
	}
}
