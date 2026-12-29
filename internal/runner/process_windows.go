package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"
)

// Shell returns the command that runs a line from the settings.
func Shell(line string) []string { return []string{"cmd.exe", "/S", "/C", line} }

// setVariable is what to type to set an environment variable. This is for PowerShell.
func setVariable(name string) string { return "$env:" + name + " = '...'" }

// newCommand is exec.CommandContext, except that cmd.exe gets its line as it was written. Quotes
// are usually escaped for the program that starts, and cmd.exe doesn't know that way.
func newCommand(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if len(args) == 4 && args[0] == "cmd.exe" && args[1] == "/S" && args[2] == "/C" {
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + args[3] + `"`}
	}
	return cmd
}

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	createJobObject           = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject   = kernel32.NewProc("SetInformationJobObject")
	queryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	assignProcessToJobObject  = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject        = kernel32.NewProc("TerminateJobObject")
	resumeProcess             = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")
)

// errRefused is what connecting to a port gives when nothing takes the connection.
const errRefused = syscall.Errno(10061) // WSAECONNREFUSED

const (
	createSuspended = 0x4

	jobProcessIDs     = 3 // JobObjectBasicProcessIdList
	jobExtendedLimits = 9 // JobObjectExtendedLimitInformation
	killOnJobClose    = 0x2000
)

// jobLimits is JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobLimits struct {
	perProcessUserTime, perJobUserTime int64
	flags                              uint32
	minWorkingSet, maxWorkingSet       uintptr
	activeProcesses                    uint32
	affinity                           uintptr
	priorityClass, schedulingClass     uint32
	io                                 [6]uint64
	processMemory, jobMemory           uintptr
	peakProcessMemory, peakJobMemory   uintptr
}

// group is an app and everything it started, so that stopping "npm run dev" also stops
// the server behind it. It is a job object: Windows ends its processes when the last
// handle closes, so they can't outlive PreScale, even if that crashes.
type group struct {
	mu  sync.Mutex
	job syscall.Handle // 0 once it has been closed
}

// startGroup starts cmd in a group of its own.
func startGroup(cmd *exec.Cmd) (*group, error) {
	job, _, err := createJobObject.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	g := &group{job: syscall.Handle(job)}
	limits := jobLimits{flags: killOnJobClose}
	if ok, _, err := setInformationJobObject.Call(job, jobExtendedLimits, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		g.kill()
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// It starts paused, or it could start others before it is in the job. And Ctrl-C is for
	// us: we stop the app ourselves.
	cmd.SysProcAttr.CreationFlags |= createSuspended | syscall.CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		g.kill()
		return nil, err
	}
	var failed error
	err = cmd.Process.WithHandle(func(process uintptr) {
		if ok, _, err := assignProcessToJobObject.Call(job, process); ok == 0 {
			failed = fmt.Errorf("AssignProcessToJobObject: %w", err)
		} else if status, _, _ := resumeProcess.Call(process); status != 0 {
			failed = fmt.Errorf("NtResumeProcess: status %#x", status)
		}
	})
	if err = errors.Join(err, failed); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		g.kill()
		return nil, err
	}
	return g, nil
}

// ask lets the group end by itself. It returns false if the system has no way to ask.
// Windows only has one for programs with a console, and most ignore it.
func (g *group) ask() bool { return false }

// kill ends whatever is left of the group.
func (g *group) kill() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		_, _, _ = terminateJobObject.Call(uintptr(g.job), 1)
		_ = syscall.CloseHandle(g.job)
		g.job = 0
	}
}

// processes returns the IDs of the group's processes.
func (g *group) processes() map[string]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]bool{}
	for size := 64; g.job != 0; size *= 4 {
		// Two 32-bit counts, then the IDs.
		list := make([]uintptr, 1+size)
		counts := (*[2]uint32)(unsafe.Pointer(&list[0]))
		header := 8 / int(unsafe.Sizeof(list[0]))
		ok, _, err := queryInformationJobObject.Call(uintptr(g.job), jobProcessIDs, uintptr(unsafe.Pointer(&list[0])), uintptr(len(list))*unsafe.Sizeof(list[0]), 0)
		if ok == 0 {
			if errors.Is(err, syscall.ERROR_MORE_DATA) {
				continue
			}
			break
		}
		for _, id := range list[header : header+int(counts[1])] {
			out[strconv.FormatUint(uint64(id), 10)] = true
		}
		break
	}
	return out
}
