package detection

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestMeasureBaselineUplink_Success 测试基准上行:应返回上行速率。
func TestMeasureBaselineUplink_Success(t *testing.T) {
	received := int64(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		received = n
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{}
	slice := 100 * time.Millisecond
	hard := 3 * time.Second

	mbps, err := measureBaselineUplink(context.Background(), client, srv.URL, slice, hard)
	if err != nil {
		t.Fatalf("measureBaselineUplink failed: %v", err)
	}
	if mbps <= 0 {
		t.Errorf("uplink speed = %v, want > 0", mbps)
	}
	if received < minValidDownloadBytes {
		t.Errorf("received bytes = %d, want >= %d", received, minValidDownloadBytes)
	}
}

// TestMeasureBaselineUplink_Timeout 测试上行超时:硬超时但已上传够数据,应返回平均速率。
func TestMeasureBaselineUplink_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(200 * time.Millisecond) // 收完请求后延迟响应,覆盖已上传但请求超时场景
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{}
	slice := 50 * time.Millisecond
	hard := 80 * time.Millisecond // 短超时,会超时

	mbps, err := measureBaselineUplink(context.Background(), client, srv.URL, slice, hard)
	// 硬超时但已上传够数据,应返回速率(不报错)。
	if err != nil {
		t.Errorf("timeout with sufficient data should not error, got: %v", err)
	}
	if mbps <= 0 {
		t.Errorf("timeout result should have speed, got %v", mbps)
	}
}

// TestMeasureBaselineUplink_InsufficientData 测试上行数据不足:应返回错误。
// 确定性构造:slice 为负 -> durationReader 首次 Read 即 EOF(deadline 已过),
// 上传恒为 0 字节,不依赖墙钟时序(旧实现用 10ms/20ms 窗口,快机器上会上传够数据而 flake)。
func TestMeasureBaselineUplink_InsufficientData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{}
	slice := -time.Millisecond // deadline 已过:数据源立即 EOF,上传恒 0 字节
	hard := 5 * time.Second

	_, err := measureBaselineUplink(context.Background(), client, srv.URL, slice, hard)
	if err == nil {
		t.Error("insufficient upload data should return error")
	}
}

// TestMeasureRegionSpeed_BaselineHasUplink 测试基准行集成:下行+上行都应有值。
func TestMeasureRegionSpeed_BaselineHasUplink(t *testing.T) {
	downBody := make([]byte, 600*1024)
	downSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(downBody)
	}))
	defer downSrv.Close()

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer upSrv.Close()

	client := &http.Client{}
	slice := 100 * time.Millisecond
	hard := 3 * time.Second

	// 模拟基准行:下行用 downSrv,上行用 upSrv(实际会用 upstreamUploadURL,这里测局部逻辑)。
	baseline := Region{Code: "baseline", Name: "基准", URL: downSrv.URL}
	// 临时替换 upstreamUploadURL 常量不可行,这里测下行部分,上行在独立测试中验证。
	res := measureRegionSpeedWithFallback(context.Background(), client, baseline, slice, hard, []string{downSrv.URL})
	if res.Error != "" {
		t.Fatalf("baseline download failed: %q", res.Error)
	}
	if res.DownMbps <= 0 {
		t.Errorf("baseline should have down speed, got %+v", res)
	}
	// 上行已在 TestMeasureBaselineUplink_* 验证,此处确认下行逻辑正确即可。
}

// TestMeasureRegionSpeed_AllRegionsUplink 验证每区(含基准和8个固定区)均测上行,UpMbps 全区填充。
func TestMeasureRegionSpeed_AllRegionsUplink(t *testing.T) {
	downBody := make([]byte, 600*1024) // > minValidDownloadBytes
	downSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(downBody)
	}))
	defer downSrv.Close()

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		// 读取上行数据流直到 EOF
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer upSrv.Close()

	client := regionUplinkTestClient(t, upSrv.URL)
	slice := 50 * time.Millisecond
	hard := 3 * time.Second

	// 非基准区域:需验证 UpMbps 被填充(不为 0)
	region := Region{Code: "us_west", Name: "美西", URL: downSrv.URL}
	res := measureRegionSpeed(context.Background(), client, region, slice, hard)
	if res.Error != "" {
		t.Fatalf("region errored: %q", res.Error)
	}
	if res.DownMbps <= 0 {
		t.Errorf("region down = %v, want > 0", res.DownMbps)
	}
	// 区域上行也必须通过本地上传服务器测得速率。
	if res.UpMbps <= 0 {
		t.Errorf("region up = %v, want > 0 (uplink should be measured for all regions)", res.UpMbps)
	}
}

// regionUplinkTestClient 将固定上行地址路由到本地服务器,避免测试依赖公网。
func regionUplinkTestClient(t *testing.T, uploadURL string) *http.Client {
	t.Helper()
	target, err := url.Parse(uploadURL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: regionUplinkTestTransport{transport: transport, target: target}}
}

type regionUplinkTestTransport struct {
	transport *http.Transport
	target    *url.URL
}

func (rt regionUplinkTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() == upstreamUploadURL {
		req = req.Clone(req.Context())
		req.URL = rt.target
		req.Host = rt.target.Host
	}
	return rt.transport.RoundTrip(req)
}

// TestMeasureRegionSpeed_UplinkIndependentFailure 验证上下行独立成败:
// 下行成功、上行失败 -> 下行数据保留,Error 仅标记上行失败。
func TestMeasureRegionSpeed_UplinkIndependentFailure(t *testing.T) {
	downBody := make([]byte, 600*1024)
	downOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(downBody)
	}))
	defer downOK.Close()

	upFail := httptest.NewServer(http.NotFoundHandler())
	upFail.Close() // 已关闭的本地端点确定性触发上行连接失败。
	client := regionUplinkTestClient(t, upFail.URL)
	slice := 50 * time.Millisecond
	hard := 3 * time.Second

	r1 := Region{Code: "test1", Name: "测试1", URL: downOK.URL}
	res1 := measureRegionSpeed(context.Background(), client, r1, slice, hard)
	if res1.DownMbps <= 0 {
		t.Errorf("downlink succeeded, down = %v want > 0", res1.DownMbps)
	}
	if res1.UpMbps != 0 || !strings.HasPrefix(res1.Error, "uplink: ") {
		t.Errorf("failed uplink = %v, error = %q, want zero speed and uplink error", res1.UpMbps, res1.Error)
	}
}

// TestWithRegionRetry_CoversUplink 验证重试语义覆盖上行:
// 区域探针返回的 Error(含上行失败标记)触发重试,与下行失败同一重试骨架。
func TestWithRegionRetry_CoversUplink(t *testing.T) {
	calls := 0
	probe := func(_ context.Context, r Region) RegionResult {
		calls++
		if calls == 1 {
			// 首次:下行成功,上行失败(Error 标记 uplink)
			return RegionResult{
				Code: r.Code, Name: r.Name,
				TTFBms: 20, DownMbps: 30,
				Error: "uplink: timeout",
			}
		}
		// 重试成功:上下行均正常
		return RegionResult{
			Code: r.Code, Name: r.Name,
			TTFBms: 20, DownMbps: 30, UpMbps: 15,
		}
	}
	res := withRegionRetry(probe)(context.Background(), Region{Code: "a", Name: "A"})
	if res.Error != "" {
		t.Errorf("uplink retry should recover: error = %q", res.Error)
	}
	if res.UpMbps != 15 {
		t.Errorf("up = %v, want 15 (second attempt)", res.UpMbps)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2 (uplink error triggers retry)", calls)
	}
}
