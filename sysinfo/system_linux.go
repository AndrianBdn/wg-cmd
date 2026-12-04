//go:build linux

package sysinfo

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func HasSystemd() bool {
	systemdDir := "/etc/systemd/system"
	if _, err := os.Stat(systemdDir); err == nil {
		return true
	}
	return false
}

func NatEnabledIPv4() bool {
	return fileIs1("/proc/sys/net/ipv4/ip_forward")
}

func NatEnabledIPv6() bool {
	return fileIs1("/proc/sys/net/ipv6/conf/all/forwarding")
}

func EnableNat(ip4, ip6 bool) error {
	if !ip4 && !ip6 {
		// nothing to change; in particular don't run "sysctl -p", which can
		// fail on unrelated stale keys in the user's sysctl.conf
		return nil
	}
	if ip4 {
		if err := writeLineToSysctlConf("net.ipv4.ip_forward=1"); err != nil {
			return err
		}
	}
	if ip6 {
		if err := writeLineToSysctlConf("net.ipv6.conf.all.forwarding=1"); err != nil {
			return err
		}
	}
	if sysctlPath() == "" {
		// no sysctl binary: apply the settings directly so they take effect
		// now; the sysctl.conf lines above keep them across reboots
		if ip4 {
			if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644); err != nil {
				return fmt.Errorf("failed to enable IPv4 forwarding: %w", err)
			}
		}
		if ip6 {
			if err := os.WriteFile("/proc/sys/net/ipv6/conf/all/forwarding", []byte("1\n"), 0o644); err != nil {
				return fmt.Errorf("failed to enable IPv6 forwarding: %w", err)
			}
		}
		return nil
	}
	return reloadSysctl()
}

// writeLineToSysctlConf appends line to /etc/sysctl.conf. It never rewrites
// existing content: if the exact setting is already present it does nothing,
// and if the file lacks a trailing newline one is added before the new line
// so we don't merge with (and corrupt) the user's last entry.
func writeLineToSysctlConf(line string) error {
	existing, err := os.ReadFile("/etc/sysctl.conf")
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read /etc/sysctl.conf: %w", err)
	}
	for _, l := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	payload := line + "\n"
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		payload = "\n" + payload
	}

	f, err := os.OpenFile("/etc/sysctl.conf", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("failed to open /etc/sysctl.conf: %w", err)
	}
	defer f.Close()
	_, err = f.WriteString(payload)
	return err
}

func reloadSysctl() error {
	path := sysctlPath()
	if path == "" {
		return nil
	}
	cmd := exec.Command(path, "-p")
	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("failed to reload sysctl: %w", err)
	}
	return nil
}

func fileIs1(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [1]byte
	_, err = f.Read(buf[:])
	if err != nil {
		return false
	}
	return buf[0] == '1'
}

func sysctlPath() string {
	return binPath("sysctl")
}

func HasIPTables() bool {
	if os.Getenv("WG_CMD_NO_DEPS") != "" {
		return true
	}
	return binPath("iptables") != ""
}

func pathNameForInterface(iface string) string {
	return "wgc-" + iface + ".path"
}

func serviceNameForInterface(iface string) string {
	return "wgc-" + iface + ".service"
}

func createSystemdPathForInterface(iface, wgdir string) error {
	wgConf := filepath.Join(wgdir, iface+".conf")
	pathContent := fmt.Sprintf("[Unit]\nDescription=Watch %s for changes", wgConf)
	pathContent += "\n\n[Path]\nPathModified=" + wgConf
	pathContent += "\n\n[Install]\nWantedBy=multi-user.target\n"
	pathName := pathNameForInterface(iface)
	pathLoc := filepath.Join("/etc/systemd/system", pathName)
	// save pathContent to pathLoc
	if err := os.WriteFile(pathLoc, []byte(pathContent), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", pathLoc, err)
	}

	// we don't need to reload systemd here, because we're going to do it later
	return nil
}

func createSystemdTargetService(iface, wgdir string) error {
	pathName := pathNameForInterface(iface)
	targetServiceName := serviceNameForInterface(iface)
	wgConf := filepath.Join(wgdir, iface+".conf")

	// sync the live interface instead of restarting it so existing tunnel
	// sessions (e.g. SSH over the VPN) survive config edits; restart only
	// when the interface is down
	applyCmd := fmt.Sprintf(
		"/bin/sh -c 'if wg show %s >/dev/null 2>&1; "+
			"then wg-quick strip %s | wg syncconf %s /dev/stdin; "+
			"else systemctl restart wg-quick@%s.service; fi'",
		iface, wgConf, iface, iface)

	targetService := fmt.Sprintf("[Unit]\nDescription=Apply WireGuard %s config\nAfter=network.target", iface)
	targetService += "\n\n[Service]\nType=oneshot\nExecStart=" + applyCmd
	targetService += "\n\n[Install]\nRequiredBy=" + pathName + "\n"

	targetServiceLoc := filepath.Join("/etc/systemd/system", targetServiceName)

	// save targetService to targetServiceLoc
	if err := os.WriteFile(targetServiceLoc, []byte(targetService), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", targetServiceLoc, err)
	}

	return nil
}

func reloadAndEnableSystemdStuff(iface string) error {
	// systemctl daemon-reload
	cmd := exec.Command("systemctl", "daemon-reload")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}

	// systemctl enable && start wg-quick@<iface>.service
	wgqSrv := "wg-quick@" + iface + ".service"
	cmd = exec.Command("systemctl", "enable", wgqSrv)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to enable %s: %w", wgqSrv, err)
	}

	cmd = exec.Command("systemctl", "start", wgqSrv)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to start %s: %w", wgqSrv, err)
	}

	return enableAndStartWatcher(iface)
}

// enableAndStartWatcher enables and starts wgc-<iface>.path and its target
// service, so every rewrite of <iface>.conf is applied to the live interface.
func enableAndStartWatcher(iface string) error {
	pathName := pathNameForInterface(iface)
	targetServiceName := serviceNameForInterface(iface)

	cmd := exec.Command("systemctl", "enable", pathName, targetServiceName)
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		log.Println("cmd:", cmd.String())
		log.Println("err:", err)
		log.Println("stdout:", stdout.String())
		log.Println("stderr:", stderr.String())
		return fmt.Errorf("failed to enable %s,%s: %w", pathName, targetServiceName, err)
	}

	cmd = exec.Command("systemctl", "start", pathName, targetServiceName)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to start %s,%s: %w: %s", pathName, targetServiceName, err, bytes.TrimSpace(out))
	}

	return nil
}

// InstallSystemdUnits writes wgc-<iface>.path and wgc-<iface>.service from
// the current templates (overwriting older ones), reloads systemd, and enables
// and starts them. Use it to upgrade units made by older versions, or to add
// them to an interface that was set up without the wizard (e.g. restored from
// a backup), where peer edits would otherwise never reach the live interface.
// It does not touch wg-quick@<iface>.service.
func InstallSystemdUnits(iface, wgdir string) error {
	if err := createSystemdPathForInterface(iface, wgdir); err != nil {
		return err
	}
	if err := createSystemdTargetService(iface, wgdir); err != nil {
		return err
	}
	cmd := exec.Command("systemctl", "daemon-reload")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}
	return enableAndStartWatcher(iface)
}

// WatcherActive reports whether wgc-<iface>.path is active, i.e. whether
// systemd will apply the next rewrite of <iface>.conf to the live interface.
func WatcherActive(iface string) bool {
	systemctl := binPath("systemctl")
	if systemctl == "" {
		return false
	}
	return exec.Command(systemctl, "is-active", "--quiet", pathNameForInterface(iface)).Run() == nil
}

// ApplyIfUnwatched applies wgConf to the live interface with wg syncconf when
// nothing else will: the interface is up but wgc-<iface>.path is not active.
// It returns true if it applied the config. If the interface is down there is
// nothing to apply (wg-quick reads the file when it starts).
func ApplyIfUnwatched(iface, wgConf string) (bool, error) {
	if WatcherActive(iface) || !NetworkInterfaceExists(iface) {
		return false, nil
	}
	hint := fmt.Sprintf("to apply edits automatically, run \"wg-cmd install-systemd-unit %s\" as root", iface)
	if !IsRoot() {
		return false, fmt.Errorf("%s is up but %s is not active, and applying the change needs root; "+
			"run \"wg syncconf %s <(wg-quick strip %s)\" as root, or %s",
			iface, pathNameForInterface(iface), iface, wgConf, hint)
	}

	// Strip into a buffer instead of piping: if wg-quick strip failed, a pipe
	// would feed wg syncconf an empty config, which removes every peer.
	stderr := &bytes.Buffer{}
	strip := exec.Command("wg-quick", "strip", wgConf)
	strip.Stderr = stderr
	stripped, err := strip.Output()
	if err != nil {
		return false, fmt.Errorf("wg-quick strip %s: %w: %s", wgConf, err, bytes.TrimSpace(stderr.Bytes()))
	}
	if len(bytes.TrimSpace(stripped)) == 0 {
		return false, fmt.Errorf("wg-quick strip %s returned an empty config; not applying it", wgConf)
	}

	sync := exec.Command("wg", "syncconf", iface, "/dev/stdin")
	sync.Stdin = bytes.NewReader(stripped)
	if out, err := sync.CombinedOutput(); err != nil {
		return false, fmt.Errorf("wg syncconf %s: %w: %s; %s", iface, err, bytes.TrimSpace(out), hint)
	}
	return true, nil
}

func CreateSystemdStuff(iface, wgdir string) error {
	if err := createSystemdPathForInterface(iface, wgdir); err != nil {
		return err
	}
	if err := createSystemdTargetService(iface, wgdir); err != nil {
		return err
	}

	return reloadAndEnableSystemdStuff(iface)
}
