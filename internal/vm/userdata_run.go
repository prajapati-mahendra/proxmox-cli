package vm

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/remote"
)

// Locations inside the VM. They are persistent, not temp directories, so the script and its log
// stay there for review after the create finishes.
const (
	linuxUserDataDir    = "/var/lib/tpx/user-data"
	linuxUserDataScript = linuxUserDataDir + "/user-data.sh"
	linuxUserDataLog    = linuxUserDataDir + "/user-data.log"

	windowsUserDataDir    = `C:\ProgramData\tpx\user-data`
	windowsUserDataScript = windowsUserDataDir + `\user-data.ps1`
	windowsUserDataRunner = windowsUserDataDir + `\run-user-data.ps1`
	windowsUserDataLog    = windowsUserDataDir + `\user-data.log`
	windowsUserDataTask   = "tpx-user-data"
)

// finishMarker is the last line written to the log. The follower stops when it sees it.
const finishMarker = "tpx: user data finished with exit code "

// logPollInterval is how often the follower asks the guest for new log bytes.
const logPollInterval = 2 * time.Second

// GuestDialer connects to a guest. The default is remote.Dial. Tests replace it.
type GuestDialer func(context.Context, remote.Options) (remote.Guest, error)

// userDataFiles are the locations reported to the user.
type userDataFiles struct {
	Script string
	Log    string
}

func userDataLocation(osLabel string) userDataFiles {
	if osLabel == OSWindows {
		return userDataFiles{Script: windowsUserDataScript, Log: windowsUserDataLog}
	}
	return userDataFiles{Script: linuxUserDataScript, Log: linuxUserDataLog}
}

// deliverUserData uploads the script into the guest and starts it in the background. It returns
// once the script is running, not when it finishes.
func deliverUserData(ctx context.Context, g remote.Guest, vm *VirtualMachine) (userDataFiles, error) {
	script := []byte(vm.Specs.Userdata.ScriptContent())
	if vm.Metadata.Labels.OS == OSWindows {
		return deliverWindows(ctx, g, script)
	}
	return deliverLinux(ctx, g, script)
}

// deliverLinux writes the script with SCP and starts it as root with nohup. The directory stays
// root-owned and 0700, so the script and log are not readable by other users.
func deliverLinux(ctx context.Context, g remote.Guest, script []byte) (userDataFiles, error) {
	f := userDataLocation(OSLinux)
	dir := linuxUserDataDir
	steps := []struct{ what, cmd string }{
		{"prepare directory", fmt.Sprintf(`sudo -n mkdir -p %[1]s && sudo -n chown "$(id -un)" %[1]s`, dir)},
	}
	for _, s := range steps {
		if err := runChecked(ctx, g, s.cmd, s.what); err != nil {
			return f, err
		}
	}
	if err := g.Upload(ctx, f.Script, script, 0o700); err != nil {
		return f, fmt.Errorf("upload script: %w", err)
	}
	// Everything under the directory belongs to root from here on.
	finish := fmt.Sprintf(`sudo -n chown -R root:root %[1]s && sudo -n chmod 0700 %[1]s && sudo -n touch %[2]s && sudo -n chmod 0600 %[2]s`,
		dir, shellQuote(f.Log))
	if err := runChecked(ctx, g, finish, "lock directory"); err != nil {
		return f, err
	}
	// The inner shell runs the script, then writes the finish marker. The outer command is
	// detached with a background job and redirected, so the SSH session ends at once.
	inner := `/bin/bash "$1" >>"$2" 2>&1 </dev/null; echo "` + finishMarker + `$?" >>"$2"`
	start := fmt.Sprintf(`sudo -n nohup sh -c '%s' tpx-user-data %s %s </dev/null >/dev/null 2>&1 &`,
		inner, shellQuote(f.Script), shellQuote(f.Log))
	if err := runChecked(ctx, g, start, "start script"); err != nil {
		return f, err
	}
	return f, nil
}

// deliverWindows writes the script over WinRM, then registers a scheduled task that runs it as
// SYSTEM. A scheduled task outlives the WinRM session, which a plain child process may not.
func deliverWindows(ctx context.Context, g remote.Guest, script []byte) (userDataFiles, error) {
	f := userDataLocation(OSWindows)
	mkdir := psCommand(fmt.Sprintf("New-Item -ItemType Directory -Force -Path %s | Out-Null", psQuote(windowsUserDataDir)))
	if err := runChecked(ctx, g, mkdir, "prepare directory"); err != nil {
		return f, err
	}
	if err := g.Upload(ctx, f.Script, script, 0); err != nil {
		return f, fmt.Errorf("upload script: %w", err)
	}
	if err := g.Upload(ctx, windowsUserDataRunner, []byte(windowsRunner(f)), 0); err != nil {
		return f, fmt.Errorf("upload runner: %w", err)
	}
	create := fmt.Sprintf(`schtasks /Create /TN %s /SC ONCE /ST 00:00 /RU SYSTEM /TR "powershell.exe -NoProfile -ExecutionPolicy Bypass -File %s" /F`,
		windowsUserDataTask, windowsUserDataRunner)
	if err := runChecked(ctx, g, create, "register task"); err != nil {
		return f, err
	}
	if err := runChecked(ctx, g, "schtasks /Run /TN "+windowsUserDataTask, "start script"); err != nil {
		return f, err
	}
	return f, nil
}

// windowsRunner is the script the scheduled task runs. It records everything in the log through a
// transcript, and it writes the finish marker last.
func windowsRunner(f userDataFiles) string {
	return "$ErrorActionPreference = 'Continue'\n" +
		"Start-Transcript -Path " + psQuote(f.Log) + " -Force | Out-Null\n" +
		"$exit = 0\n" +
		"try {\n" +
		"    & " + psQuote(f.Script) + "\n" +
		"    if ($LASTEXITCODE) { $exit = $LASTEXITCODE }\n" +
		"} catch {\n" +
		"    Write-Output (\"tpx: user data error: \" + $_)\n" +
		"    $exit = 1\n" +
		"}\n" +
		"Write-Output (\"" + finishMarker + "\" + $exit)\n" +
		"Stop-Transcript | Out-Null\n"
}

// removeWindowsTask deletes the scheduled task once the script has finished, so no SYSTEM task is
// left on the VM. It is called only after the finish marker was read. A failure is a warning,
// because the script's exit code is the result that matters.
func removeWindowsTask(ctx context.Context, g remote.Guest, w io.Writer) {
	if err := runChecked(ctx, g, "schtasks /Delete /TN "+windowsUserDataTask+" /F", "remove scheduled task"); err != nil {
		fmt.Fprintf(w, "warning: %v\n", err)
	}
}

// followUserData streams the log to out, from the start, until the finish marker appears or ctx
// ends. It returns the script's exit code.
func followUserData(ctx context.Context, g remote.Guest, osLabel, logPath string, poll time.Duration, out io.Writer) (int, error) {
	if poll <= 0 {
		poll = logPollInterval
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	var offset int
	var window string // recent text, so a marker split across reads is still found
	for {
		data, err := readLogFrom(ctx, g, osLabel, logPath, offset)
		if err == nil && len(data) > 0 {
			out.Write(data)
			offset += len(data)
			window += string(data)
			if code, ok := exitCodeIn(window); ok {
				return code, nil
			}
			if len(window) > 512 {
				window = window[len(window)-512:]
			}
		}
		select {
		case <-ctx.Done():
			if ctx.Err() == context.Canceled {
				return 0, context.Canceled
			}
			return 0, fmt.Errorf("script did not finish in time; it may still be running (log: %s)", logPath)
		case <-ticker.C:
		}
	}
}

// readLogFrom returns the log bytes from offset onward. An empty result means nothing new. A
// missing log returns an error, which the follower treats as "not yet" and retries.
func readLogFrom(ctx context.Context, g remote.Guest, osLabel, logPath string, offset int) ([]byte, error) {
	var cmd string
	if osLabel == OSWindows {
		cmd = psCommand(fmt.Sprintf(
			"$fs=[IO.File]::Open(%s,'Open','Read','ReadWrite'); try { $n=$fs.Length; if ($n -gt %[2]d) { $buf=New-Object byte[] ($n-%[2]d); $null=$fs.Seek(%[2]d,'Begin'); $null=$fs.Read($buf,0,$buf.Length); [Convert]::ToBase64String($buf) } } finally { $fs.Close() }",
			psQuote(logPath), offset))
	} else {
		cmd = fmt.Sprintf("sudo -n tail -c +%d %s | base64 | tr -d '\\n'", offset+1, shellQuote(logPath))
	}
	res, err := g.Run(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("read log: exit %d", res.ExitCode)
	}
	text := strings.TrimSpace(res.Stdout)
	if text == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(text)
}

// exitCodeIn finds the finish marker in text and returns the exit code that follows it.
func exitCodeIn(text string) (int, bool) {
	i := strings.LastIndex(text, finishMarker)
	if i < 0 {
		return 0, false
	}
	rest := text[i+len(finishMarker):]
	if j := strings.IndexAny(rest, "\r\n"); j >= 0 {
		rest = rest[:j]
	}
	code, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil {
		return 0, false
	}
	return code, true
}

// runChecked runs cmd and fails on a transport error or a non-zero exit code.
func runChecked(ctx context.Context, g remote.Guest, cmd, what string) error {
	res, err := g.Run(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s: exit %d: %s", what, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// psQuote quotes s as a PowerShell single-quoted string.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// psCommand wraps a PowerShell script in a cmd.exe command line. The script must not contain
// double quotes.
func psCommand(script string) string {
	return "powershell.exe -NoProfile -NonInteractive -Command \"" + script + "\""
}
