//go:build windows

package legacyxray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsProcess struct{ handle windows.Handle }

func openProcess(pid int) (processHandle, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return &windowsProcess{handle}, nil
}

func (p *windowsProcess) Identity() (processIdentity, error) {
	state, err := windows.WaitForSingleObject(p.handle, 0)
	if err != nil {
		return processIdentity{}, err
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		return processIdentity{}, errors.New("process exited during identity inspection")
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(p.handle, &created, &exited, &kernel, &user); err != nil {
		return processIdentity{}, err
	}
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(p.handle, 0, &buffer[0], &size); err != nil {
		return processIdentity{}, err
	}
	executable := windows.UTF16ToString(buffer[:size])
	info, err := os.Stat(executable)
	if err != nil {
		return processIdentity{}, err
	}
	arguments, err := windowsProcessArguments(p.handle)
	if err != nil {
		return processIdentity{}, err
	}
	state, err = windows.WaitForSingleObject(p.handle, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return processIdentity{}, errors.New("process exited during identity inspection")
	}
	return processIdentity{Executable: executable, Arguments: arguments, StartToken: fmt.Sprintf("%d:%d", created.HighDateTime, created.LowDateTime), ExecutableInfo: info}, nil
}

func windowsProcessArguments(handle windows.Handle) ([]string, error) {
	var size uint32
	windows.NtQueryInformationProcess(handle, windows.ProcessCommandLineInformation, nil, 0, &size)
	if size < uint32(unsafe.Sizeof(windows.NTUnicodeString{})) || size > 128*1024 {
		return nil, errors.New("cannot read process command line safely")
	}
	buffer := make([]byte, size)
	if err := windows.NtQueryInformationProcess(handle, windows.ProcessCommandLineInformation, unsafe.Pointer(&buffer[0]), size, &size); err != nil {
		return nil, err
	}
	value := (*windows.NTUnicodeString)(unsafe.Pointer(&buffer[0]))
	begin := uintptr(unsafe.Pointer(&buffer[0]))
	text := uintptr(unsafe.Pointer(value.Buffer))
	if value.Length%2 != 0 || text < begin || text+uintptr(value.Length) > begin+uintptr(len(buffer)) {
		return nil, errors.New("invalid process command line buffer")
	}
	commandLine := windows.UTF16ToString(unsafe.Slice(value.Buffer, int(value.Length)/2))
	return windows.DecomposeCommandLine(commandLine)
}

func (p *windowsProcess) Terminate(expected processIdentity) error {
	actual, err := p.Identity()
	if err != nil {
		return err
	}
	if !sameProcessIdentity(expected, actual) {
		return errors.New("process identity changed before termination")
	}
	return windows.TerminateProcess(p.handle, 0)
}

func (p *windowsProcess) Wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := windows.WaitForSingleObject(p.handle, 100)
		if err != nil {
			return err
		}
		if state == windows.WAIT_OBJECT_0 {
			return nil
		}
		if state != uint32(windows.WAIT_TIMEOUT) {
			return errors.New("unexpected process wait state")
		}
	}
}

func (p *windowsProcess) Close() error { return windows.CloseHandle(p.handle) }
