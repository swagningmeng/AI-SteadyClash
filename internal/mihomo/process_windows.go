package mihomo

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 10+ WinBase.h: ProcThreadAttributeValue(JobList, false, true, false).
const procThreadAttributeJobList = 0x00020000 | 13

func startCore(ctx context.Context, dir string, args, env []string) (int, func() error, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("create job: %w", err)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return 0, nil, fmt.Errorf("set job limits: %w", err)
	}
	child, err := createInJob(job, dir, args, env)
	if err != nil {
		windows.CloseHandle(job)
		return 0, nil, fmt.Errorf("launch in job: %w", err)
	}
	windows.CloseHandle(child.Thread)
	// Only the parent holds the job. Closing its last handle terminates the
	// whole process tree, even if the tray application itself crashed.
	release := sync.OnceFunc(func() { windows.CloseHandle(job) })
	stop := context.AfterFunc(ctx, release)
	return int(child.ProcessId), func() error {
		defer windows.CloseHandle(child.Process)
		defer release()
		defer stop()
		if _, err := windows.WaitForSingleObject(child.Process, windows.INFINITE); err != nil {
			return fmt.Errorf("wait for mihomo: %w", err)
		}
		var code uint32
		if err := windows.GetExitCodeProcess(child.Process, &code); err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("mihomo exited with status %d", code)
		}
		return nil
	}, nil
}

func createInJob(job windows.Handle, dir string, args, env []string) (windows.ProcessInformation, error) {
	// Assign atomically at creation time. Post-start assignment would let
	// the core escape if the parent died between creation and assignment.
	var pi windows.ProcessInformation
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return pi, err
	}
	defer attrs.Delete()
	if err := attrs.Update(procThreadAttributeJobList, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return pi, err
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()
	si.Flags = windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	app, err := windows.UTF16PtrFromString(args[0])
	if err != nil {
		return pi, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return pi, err
	}
	cwd, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return pi, err
	}
	block := utf16.Encode([]rune(strings.Join(env, "\x00") + "\x00\x00"))
	const flags = windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT
	err = windows.CreateProcess(app, line, nil, nil, false, flags, &block[0], cwd, &si.StartupInfo, &pi)
	return pi, err
}
