package form

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/jack-work/ebac/sdk/model"
)

var rootTrustedPath = model.TrustedConfigPath

func UserTrustedPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "ebac", "config.json")
}

func PreferRootElseUserTrusted() {
	if _, err := os.Lstat(rootTrustedPath); !errors.Is(err, os.ErrNotExist) {
		ResetTrusted(rootTrustedPath)
		return
	}
	u := UserTrustedPath()
	if _, err := os.Lstat(u); u == "" || err != nil {
		ResetTrusted(rootTrustedPath)
		return
	}
	ResetTrusted(u)
}

func trustedFileGuarded(path string) error {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	for _, c := range []struct {
		name string
		fi   os.FileInfo
	}{{path, fi}, {filepath.Dir(path), dir}} {
		if st, ok := c.fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("%s is owned by uid %d, neither root nor this user", c.name, st.Uid)
		}
		if c.fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s is writable by group or others (%s)", c.name, c.fi.Mode().Perm())
		}
	}
	return nil
}
