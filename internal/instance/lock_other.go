//go:build !linux

package instance

// 其他平台保持原有启动方式。
func Lock(string) (func(), error) { return func() {}, nil }
