//go:build !linux

package sysinfo

import (
	"errors"
	"os"
)

func NatEnabledIPv4() bool {
	return false
}

func NatEnabledIPv6() bool {
	return false
}

func EnableNat(ip4, ip6 bool) error {
	return errors.New("not implemented")
}

func HasSystemd() bool {
	return false
}

func CreateSystemdStuff(iface, wgdir string) error {
	return errors.New("not implemented")
}

func InstallSystemdUnits(iface, wgdir string) error {
	return errors.New("not implemented")
}

func WatcherActive(iface string) bool {
	return false
}

// ApplyIfUnwatched is a no-op outside Linux: there is no live interface to sync.
func ApplyIfUnwatched(iface, wgConf string) (bool, error) {
	return false, nil
}

func HasIPTables() bool {
	return os.Getenv("WG_CMD_NO_DEPS") != ""
}
