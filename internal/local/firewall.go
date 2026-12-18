package local

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// openFirewall makes sure the host firewall lets other devices reach the app
// port and lets mDNS (UDP 5353) through. Every change is confirmed first and
// may prompt for an admin password.
func openFirewall(name string, port int, binary string) {
	ui.Header("Firewall")
	switch runtime.GOOS {
	case "linux":
		linuxFirewall(name, port)
	case "darwin":
		macFirewall(binary)
	case "windows":
		windowsFirewall(name, port)
	default:
		ui.Info("no firewall support for %s; make sure TCP %d and UDP 5353 are open", runtime.GOOS, port)
	}
}

func linuxFirewall(name string, port int) {
	p := strconv.Itoa(port)
	if out, _ := run.Out("systemctl", "is-active", "ufw"); out == "active" && run.Has("ufw") {
		ui.Info("ufw is active")
		ui.Creating(fmt.Sprintf("firewall rules on this computer that let TCP %d and mDNS (UDP 5353) in", port), ui.Free)
		if !ui.Confirm(fmt.Sprintf("Allow TCP %d and mDNS (UDP 5353) through ufw? (uses sudo)", port), true) {
			return
		}
		ok := sudo("ufw", "allow", p+"/tcp", "comment", "deployablerepo "+name) == nil
		ok = sudo("ufw", "allow", "5353/udp", "comment", "mDNS") == nil && ok
		report(ok, "ufw rules added", "sudo ufw allow "+p+"/tcp && sudo ufw allow 5353/udp")
		return
	}
	if out, _ := run.Out("firewall-cmd", "--state"); out == "running" {
		ui.Info("firewalld is running")
		ui.Creating(fmt.Sprintf("firewall rules on this computer that let TCP %d and mDNS (UDP 5353) in", port), ui.Free)
		if !ui.Confirm(fmt.Sprintf("Open TCP %d and mDNS in firewalld (now and permanently)? (uses sudo)", port), true) {
			return
		}
		ok := true
		for _, extra := range [][]string{nil, {"--permanent"}} {
			ok = sudo(append([]string{"firewall-cmd", "--add-port=" + p + "/tcp"}, extra...)...) == nil && ok
			ok = sudo(append([]string{"firewall-cmd", "--add-service=mdns"}, extra...)...) == nil && ok
		}
		report(ok, "firewalld ports opened", "sudo firewall-cmd --add-port="+p+"/tcp --permanent && sudo firewall-cmd --reload")
		return
	}
	ui.OK("no ufw or firewalld firewall is active; nothing to open")
	ui.Info("%s", ui.Dim("If you use raw nftables/iptables rules, allow TCP "+p+" and UDP 5353 yourself."))
}

func macFirewall(binary string) {
	const fw = "/usr/libexec/ApplicationFirewall/socketfilterfw"
	out, err := run.Out(fw, "--getglobalstate")
	if err != nil || !strings.Contains(out, "enabled") {
		ui.OK("macOS application firewall is off; nothing to open")
		return
	}
	ui.Info("macOS application firewall is on; it filters by program, not port")
	bins := []string{}
	if p, err := exec.LookPath(binary); err == nil {
		bins = append(bins, p)
	}
	if self, err := os.Executable(); err == nil {
		bins = append(bins, self) // answers mDNS
	}
	ui.Creating("firewall exceptions on this computer for "+strings.Join(names(bins), " and "), ui.Free)
	if !ui.Confirm("Allow incoming connections for "+strings.Join(names(bins), " and ")+"? (uses sudo)", true) {
		return
	}
	ok := true
	for _, b := range bins {
		ok = sudo(fw, "--add", b) == nil && ok
		ok = sudo(fw, "--unblockapp", b) == nil && ok
	}
	report(ok, "firewall exceptions added", "sudo "+fw+" --add <binary> && sudo "+fw+" --unblockapp <binary>")
}

func names(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

func windowsFirewall(name string, port int) {
	rule := "deployablerepo " + name + " " + strconv.Itoa(port)
	if _, err := run.Out("netsh", "advfirewall", "firewall", "show", "rule", "name="+rule); err == nil {
		ui.OK("Windows Firewall rule %q already exists", rule)
		return
	}
	ui.Creating(fmt.Sprintf("Windows Firewall rules on this computer for TCP %d and mDNS (UDP 5353)", port), ui.Free)
	if !ui.Confirm(fmt.Sprintf("Add Windows Firewall rules for TCP %d and UDP 5353 (mDNS)? (needs an Administrator terminal)", port), true) {
		return
	}
	_, err1 := run.Out("netsh", "advfirewall", "firewall", "add", "rule", "name="+rule, "dir=in", "action=allow", "protocol=TCP", "localport="+strconv.Itoa(port))
	_, err2 := run.Out("netsh", "advfirewall", "firewall", "add", "rule", "name=deployablerepo mDNS", "dir=in", "action=allow", "protocol=UDP", "localport=5353")
	report(err1 == nil && err2 == nil, "firewall rules added",
		`netsh advfirewall firewall add rule name="`+rule+`" dir=in action=allow protocol=TCP localport=`+strconv.Itoa(port))
}

func sudo(args ...string) error {
	if os.Geteuid() == 0 {
		return run.Interactive(args[0], args[1:]...)
	}
	return run.Interactive("sudo", args...)
}

func report(ok bool, msg, manual string) {
	if ok {
		ui.OK("%s", msg)
		return
	}
	ui.Warn("couldn't change the firewall automatically. Run this yourself (as admin):")
	ui.Cmd(manual)
}
