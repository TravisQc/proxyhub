package store

import (
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestMonitorSamplesVersionedSharedExecution(t *testing.T) {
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
	started := time.Now().UTC().Add(-time.Second)
	finished := started.Add(50 * time.Millisecond)
	for i := 0; i < 2; i++ {
		if err := s.SaveMonitorSampleVersioned(id, true, 50, started, finished, "monitor-v2"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveMonitorSampleVersioned(id, false, 0, time.Time{}, finished, "monitor-v2"); err != nil {
		t.Fatal(err)
	}
	facts, err := s.SharedNodeFacts(id, "monitor", "")
	if err != nil || len(facts) != 1 {
		t.Fatalf("monitor facts=%d err=%v", len(facts), err)
	}
	if facts[0].OptionsVersion != "monitor-v2" || !facts[0].EffectiveAt.Equal(started) || !facts[0].FinishedAt.Equal(finished) {
		t.Fatalf("monitor execution metadata lost: %+v", facts[0])
	}
	samples, err := s.ListMonitorSamples(id, 10)
	if err != nil || len(samples) != 1 || !samples[0].CheckedAt.Equal(started) || !samples[0].OK || samples[0].LatencyMs != 50 {
		t.Fatalf("monitor view=%+v err=%v", samples, err)
	}
	if err := s.SaveMonitorSample(id, false, 0, started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.SharedNodeFacts(id, "monitor", sharedAdapterVersion)
	if err != nil || len(legacy) != 1 {
		t.Fatalf("adapter wrapper fact=%d err=%v", len(legacy), err)
	}
}

func TestMonitorSamplesRoundtrip(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()

	if err := s.SaveMonitorSample("a.example.com:443", true, 88, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMonitorSample("a.example.com:443", false, 0, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// 窗口外旧数据:prune 后应消失
	if err := s.SaveMonitorSample("a.example.com:443", true, 50, now.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	samples, err := s.ListMonitorSamples("a.example.com:443", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 3 {
		t.Fatalf("samples = %d, want 3", len(samples))
	}
	// 新到旧
	if !samples[0].OK || samples[0].LatencyMs != 88 {
		t.Errorf("latest = %+v, want ok/88ms", samples[0])
	}
	if samples[1].OK {
		t.Errorf("second = %+v, want failed sample", samples[1])
	}

	if err := s.PruneMonitorSamples(now.Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	samples, _ = s.ListMonitorSamples("a.example.com:443", 10)
	if len(samples) != 2 {
		t.Errorf("after prune samples = %d, want 2", len(samples))
	}
}
