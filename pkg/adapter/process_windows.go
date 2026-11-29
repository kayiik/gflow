package adapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	processTerminateAccess = 0x0001
	processQueryAccess     = 0x0400
)

func configureProcessTree(cmd *exec.Cmd) error {
	if err := ensureAdapterLifecycleJob(); err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
	return nil
}

var adapterLifecycleJob struct {
	once   sync.Once
	handle windows.Handle
	err    error
}

// ensureAdapterLifecycleJob keeps all adapter descendants in a job tied to the
// gflow host. If the host is force-terminated, Windows closes this handle and
// kills the adapter tree instead of leaving provider processes behind.
func ensureAdapterLifecycleJob() error {
	adapterLifecycleJob.once.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			adapterLifecycleJob.err = fmt.Errorf("create adapter lifecycle job: %w", err)
			return
		}
		limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&limits)),
			uint32(unsafe.Sizeof(limits)),
		); err != nil {
			_ = windows.CloseHandle(job)
			adapterLifecycleJob.err = fmt.Errorf("configure adapter lifecycle job: %w", err)
			return
		}
		if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
			_ = windows.CloseHandle(job)
			adapterLifecycleJob.err = fmt.Errorf("contain gflow process in adapter lifecycle job: %w", err)
			return
		}
		adapterLifecycleJob.handle = job
	})
	return adapterLifecycleJob.err
}

// taskkill terminates the adapter and its descendants on normal shutdown. The
// host lifecycle job above covers forced host termination if taskkill cannot
// run or a descendant escapes a graceful close.
func terminateProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	directory, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("resolve Windows system directory for adapter termination: %w", err)
	}
	path := filepath.Join(directory, "taskkill.exe")
	kill := exec.CommandContext(ctx, path, "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
	kill.Stdout = io.Discard
	kill.Stderr = io.Discard
	killErr := kill.Run()
	if waitErr := waitForProcessExit(ctx, cmd.Process); waitErr == nil {
		return nil
	} else if killErr == nil {
		return fmt.Errorf("wait for adapter process tree termination: %w", waitErr)
	}

	if terminateErr := terminateProcessDirect(cmd); terminateErr != nil && !errors.Is(terminateErr, os.ErrProcessDone) {
		return errors.Join(
			fmt.Errorf("terminate adapter process tree: %w", killErr),
			fmt.Errorf("terminate adapter process: %w", terminateErr),
		)
	}
	return fmt.Errorf("terminate adapter process tree: %w", killErr)
}

func waitForProcessExit(ctx context.Context, process *os.Process) error {
	handle, err := windows.OpenProcess(processTerminateAccess|processQueryAccess, false, uint32(process.Pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(handle)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		ret, err := windows.WaitForSingleObject(handle, 50)
		if err != nil {
			return err
		}
		switch ret {
		case uint32(windows.WAIT_OBJECT_0):
			return nil
		case uint32(windows.WAIT_TIMEOUT):
			continue
		default:
			return fmt.Errorf("wait for process returned %d", ret)
		}
	}
}

func terminateProcessDirect(cmd *exec.Cmd) error {
	handle, err := windows.OpenProcess(processTerminateAccess, false, uint32(cmd.Process.Pid))
	if err != nil {
		if isSharingViolation(err) {
			return cmd.Process.Kill()
		}
		return err
	}
	defer windows.CloseHandle(handle)

	ret, _, err := procTerminateProcess.Call(uintptr(handle), uintptr(1))
	if ret == 0 {
		if e, ok := err.(windows.Errno); ok && e == windows.ERROR_SHARING_VIOLATION {
			return cmd.Process.Kill()
		}
		return fmt.Errorf("terminate process: %w", err)
	}
	return nil
}

func isSharingViolation(err error) bool {
	if e, ok := err.(windows.Errno); ok {
		return e == windows.ERROR_SHARING_VIOLATION
	}
	return false
}

var (
	modkernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procTerminateProcess = modkernel32.NewProc("TerminateProcess")
)
