package subscription

import (
	"testing"
	"time"
)

func TestMergePool_DetectionPrecedence(t *testing.T) {
	earlier := time.Unix(100, 0)
	later := earlier.Add(time.Minute)
	unchecked := Node{Available: true}
	tcpFail := Node{
		DetectionKind: DetectionKindHealth, LastCheck: later, Latency: 300,
		DetectionFailReason: "refused", DetectionFailDetail: "connection refused",
	}
	// 手动 quick 也写 DetectionLastCheck,但不是真实代理检测。
	quickOK := Node{DetectionKind: DetectionKindHealth, DetectionLastCheck: earlier, Available: true, Latency: 5}
	realOK := Node{DetectionKind: DetectionKindReal, DetectionLastCheck: earlier, Available: true, Latency: 75}
	realFail := Node{
		DetectionKind: DetectionKindReal, DetectionLastCheck: later, LastCheck: later, Latency: 500,
		DetectionFailReason: "timeout", DetectionFailDetail: "i/o timeout",
	}
	recovered := realOK
	recovered.DetectionLastCheck = later.Add(time.Minute)
	atLimit := tcpFail
	atLimit.LastCheck = earlier.Add(24 * time.Hour)
	expired := tcpFail
	expired.LastCheck = atLimit.LastCheck.Add(time.Nanosecond)
	legacy := Node{DetectionLastCheck: earlier, Available: true, Latency: 15}
	snapshot := tcpFail
	snapshot.LastCheck = time.Time{} // 快照不持久化 LastCheck。
	tied := realOK
	tied.DetectionLastCheck = realFail.DetectionLastCheck

	for _, tt := range []struct {
		name                string
		old, incoming, want Node
	}{
		{"旧池未检测不抹掉本轮TCP失败", unchecked, tcpFail, tcpFail},
		{"旧池未检测不抹掉本轮真实判定", unchecked, realFail, realFail},
		{"旧快照只有时间戳不阻止TCP更新", legacy, tcpFail, tcpFail},
		{"旧quick时间戳不阻止TCP更新", quickOK, tcpFail, tcpFail},
		{"真实判定不降级为TCP", realOK, tcpFail, realOK},
		{"恰满24小时仍保留真实判定", realOK, atLimit, realOK},
		{"超过24小时采纳本轮TCP失败", realOK, expired, expired},
		{"本轮真实检测失败", realOK, realFail, realFail},
		{"真实检测时间相同取本轮", realFail, tied, tied},
		{"本轮恢复清除旧失败", realFail, recovered, recovered},
		{"真实成功清除旧TCP失败", tcpFail, recovered, recovered},
		{"旧池有更新的真实检测", realFail, realOK, realFail},
		{"未检测导入继承TCP失败", tcpFail, unchecked, tcpFail},
		{"未检测导入继承无时间戳的快照判定", snapshot, unchecked, snapshot},
		{"未检测导入继承真实判定", realFail, unchecked, realFail},
	} {
		t.Run(tt.name, func(t *testing.T) {
			old, incoming := tt.old, tt.incoming
			old.Server, incoming.Server = "example.com", "example.com"
			old.Port, incoming.Port = 443, 443
			old.BandwidthCheck, old.BandwidthDownMbps, old.BandwidthUpMbps = earlier, 42, 21
			got := MergePool([]*Node{&old}, []*Node{&incoming})[0]
			want := tt.want
			if got.DetectionKind != want.DetectionKind || !got.DetectionLastCheck.Equal(want.DetectionLastCheck) ||
				got.Available != want.Available || got.Latency != want.Latency ||
				got.DetectionFailReason != want.DetectionFailReason || got.DetectionFailDetail != want.DetectionFailDetail {
				t.Errorf("检测状态不一致: kind=%q detected=%v available=%v latency=%d reason=%q detail=%q",
					got.DetectionKind, got.DetectionLastCheck, got.Available, got.Latency, got.DetectionFailReason, got.DetectionFailDetail)
			}
			// LastCheck 记录本轮聚合检查时间,与最终选中的可用性判定独立。
			if !tt.incoming.LastCheck.IsZero() && !got.LastCheck.Equal(tt.incoming.LastCheck) {
				t.Errorf("本轮 LastCheck 被覆盖: got %v, want %v", got.LastCheck, tt.incoming.LastCheck)
			}
			if tt.incoming.Unchecked() && !got.LastCheck.Equal(tt.old.LastCheck) {
				t.Errorf("未检测导入丢失 LastCheck: got %v, want %v", got.LastCheck, tt.old.LastCheck)
			}
			if !got.BandwidthCheck.Equal(earlier) || got.BandwidthDownMbps != 42 || got.BandwidthUpMbps != 21 {
				t.Error("检测判定选择不应影响带宽继承")
			}
		})
	}
}

func TestMergePool_StaleDoesNotMutateOldPool(t *testing.T) {
	old := &Node{Server: "example.com", Port: 443, Source: "机场A"}
	got := MergePool([]*Node{old}, nil)[0]
	if old.Stale || !old.LastSeen.IsZero() {
		t.Error("标记消失节点时不应修改在线旧池")
	}
	if !got.Stale || got.LastSeen.IsZero() {
		t.Error("合并结果应标记 stale 并补全 LastSeen")
	}
}
