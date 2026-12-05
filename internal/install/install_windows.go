//go:build windows

package install

import (
	"fmt"
	"io"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// userPathKey is HKCU\Environment, where the USER Path lives
// (no admin needed, unlike the system Path).
const userPathKey = `Environment`

// readUserPath reads the USER Path value, preserving whether
// it is REG_EXPAND_SZ (the usual case, it holds %...% refs) or
// REG_SZ, so writes keep the same type.
func readUserPath() (value string, expand bool, err error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, userPathKey, registry.QUERY_VALUE)
	if err != nil {
		return "", false, err
	}
	defer key.Close()
	// GetStringValue returns the raw (unexpanded) string plus
	// its type, for both REG_SZ and REG_EXPAND_SZ.
	value, valType, err := key.GetStringValue("Path")
	if err != nil {
		if err == registry.ErrNotExist {
			return "", false, nil // no user Path yet: start empty
		}
		return "", false, err
	}
	return value, valType == registry.EXPAND_SZ, nil
}

// writeUserPath writes the USER Path value back, keeping the
// original value type.
func writeUserPath(value string, expand bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, userPathKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if expand {
		return key.SetExpandStringValue("Path", value)
	}
	return key.SetStringValue("Path", value)
}

// pathHasDir reports whether dir is already a Path entry
// (case-insensitive: Windows paths are).
func pathHasDir(path, dir string) bool {
	for _, entry := range strings.Split(path, ";") {
		if strings.EqualFold(strings.TrimSpace(entry), dir) {
			return true
		}
	}
	return false
}

// ensureOnPath adds the install dir to the USER Path
// (HKCU\Environment, no admin). New terminals pick it up;
// already-open ones do not.
func ensureOnPath(out io.Writer) error {
	dir := InstallDir()
	path, expand, err := readUserPath()
	if err != nil {
		return fmt.Errorf("cannot read the user Path: %w", err)
	}
	if pathHasDir(path, dir) {
		fmt.Fprintf(out, "%s is already on the user Path.\n", dir)
		return nil
	}
	if path != "" && !strings.HasSuffix(path, ";") {
		path += ";"
	}
	if err := writeUserPath(path+dir, expand); err != nil {
		return fmt.Errorf("cannot add %s to the user Path: %w", dir, err)
	}
	fmt.Fprintf(out, "Added %s to the user Path (new terminals will find gopencode).\n", dir)
	return nil
}

// removeFromPath removes the install dir from the USER Path
// (HKCU\Environment, no admin).
func removeFromPath(out io.Writer) error {
	dir := InstallDir()
	path, expand, err := readUserPath()
	if err != nil {
		return fmt.Errorf("cannot read the user Path: %w", err)
	}
	if !pathHasDir(path, dir) {
		fmt.Fprintf(out, "%s is not on the user Path (nothing to remove).\n", dir)
		return nil
	}
	kept := []string{}
	for _, entry := range strings.Split(path, ";") {
		if strings.EqualFold(strings.TrimSpace(entry), dir) || strings.TrimSpace(entry) == "" {
			continue
		}
		kept = append(kept, entry)
	}
	if err := writeUserPath(strings.Join(kept, ";"), expand); err != nil {
		return fmt.Errorf("cannot remove %s from the user Path: %w", dir, err)
	}
	fmt.Fprintf(out, "Removed %s from the user Path.\n", dir)
	return nil
}

// removeSelf deletes the installed binary. A running .exe
// cannot delete itself on Windows, so this spawns a detached
// cmd.exe that waits one second (this process is gone by
// then) and deletes the binary, then removes the install dir
// if it is empty. The message says so plainly instead of
// pretending the file is already gone.
func removeSelf(target string, out io.Writer) error {
	dir := InstallDir()
	// ping -n 2 waits ~1s; the del runs after this process
	// exits. rmdir only removes an empty dir, so it is a
	// no-op if anything else is left in it.
	script := fmt.Sprintf(`ping -n 2 127.0.0.1 >nul & del /F /Q "%s" & rmdir "%s"`, target, dir)
	cmd := exec.Command("cmd.exe", "/C", script)
	cmd.SysProcAttr = &windows.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot schedule the self-delete of %s (close gopencode and delete it by hand): %w", target, err)
	}
	fmt.Fprintf(out, "%s is the running binary and cannot delete itself; it will be removed when this process exits.\n", target)
	return nil
}
