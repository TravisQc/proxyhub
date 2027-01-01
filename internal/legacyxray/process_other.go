//go:build !linux && !windows

package legacyxray

import "errors"

func openProcess(int) (processHandle, error) {
	return nil, errors.New("safe legacy Xray process inspection is unavailable on this platform")
}
