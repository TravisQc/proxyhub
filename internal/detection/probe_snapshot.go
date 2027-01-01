package detection

import "time"

const (
	customStability = 1 << iota
	customRegionSpeed
	customUnlock
	customEgress
	customBaseline
)

// ProbeSnapshot captures settings once, before queueing. Default factories are
// rebound to the snapshot so a later settings edit cannot alter an accepted job.
func (d *Detector) ProbeSnapshot(extra any) (*Detector, string, error) {
	bandwidth, exam := d.resolveBandwidthConfig(), d.resolveExamConfig()
	var direct DirectEgressConfig
	if d.directEgressConfig != nil {
		direct = d.directEgressConfig()
	}
	version, err := OptionsVersion(struct {
		Adapter      string
		TCP, Request time.Duration
		Bandwidth    BandwidthConfig
		Exam         ExamConfig
		Direct       DirectEgressConfig
		Extra        any
	}{"shared-probe-v1", d.tcpTimeout, d.requestTimeout, bandwidth, exam, direct, extra})
	if err != nil {
		return nil, "", err
	}
	copy := NewDetector(d.nodeConcurrency, d.tcpTimeout, d.requestTimeout)
	copy.coordinator = d.probeCoordinator()
	copy.sharedDirectDialerCache = d.sharedDirectDialerCache
	if copy.sharedDirectDialerCache == nil {
		copy.sharedDirectDialerCache = &d.directDialerCache
	}
	copy.bandwidthConfig = func() BandwidthConfig { return bandwidth }
	copy.examConfig = func() ExamConfig { return exam }
	copy.directEgressConfig = func() DirectEgressConfig { return direct }
	copy.customFactories = d.customFactories
	if d.customFactories&customStability != 0 {
		copy.stabilityProbeFactory = d.stabilityProbeFactory
	}
	if d.customFactories&customRegionSpeed != 0 {
		copy.regionSpeedProbeFactory = d.regionSpeedProbeFactory
	}
	if d.customFactories&customUnlock != 0 {
		copy.unlockProbeFactory = d.unlockProbeFactory
	}
	if d.customFactories&customEgress != 0 {
		copy.egressProbeFactory = d.egressProbeFactory
	}
	if d.customFactories&customBaseline != 0 {
		copy.baselineDownProbeFactory = d.baselineDownProbeFactory
	}
	return copy, version, nil
}
