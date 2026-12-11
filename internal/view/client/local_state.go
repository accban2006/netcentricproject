package client

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// localState is what the client keeps on disk and the server does not know:
// the sign-in per tab slot, and per account the alerts on/off choice and the
// alert history. Every file lives in root()/mangahub and is written by
// temp file + rename, so a tab reloading at the same moment (or a second tab
// of the account) never reads a half-written file.
type localState struct {
	root func() (string, error) // os.UserConfigDir in production; a temp dir in tests
}

// savedSignIn lets a browser tab reload (ttyd starts a new client process) keep the account.
type savedSignIn struct {
	Username string `json:"username"`
	Token    string `json:"token"`
}

// file names one file. Hex keeps the key file-safe and distinct on
// case-insensitive file systems.
func (s localState) file(prefix, key, ext string) (string, error) {
	dir, err := s.root()
	if err != nil {
		return "", fmt.Errorf("no settings directory: %w", err)
	}
	return filepath.Join(dir, "mangahub", prefix+hex.EncodeToString([]byte(key))+ext), nil
}

func writeAtomic(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*.tmp") // created 0600
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// readJSON reports found=false, with no error, when the file does not exist.
func readJSON(path string, v any) (found bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, v)
	}
	return err == nil, err
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SignIn returns the sign-in kept for slot. An empty slot keeps nothing.
func (s localState) SignIn(slot string) (savedSignIn, bool, error) {
	var in savedSignIn
	if slot == "" {
		return in, false, nil
	}
	path, err := s.file("session-", slot, ".json")
	if err != nil {
		return in, false, err
	}
	found, err := readJSON(path, &in)
	if err != nil {
		return in, false, fmt.Errorf("saved session unreadable: %w", err)
	}
	return in, found, nil
}

func (s localState) SaveSignIn(slot string, in savedSignIn) error {
	if slot == "" {
		return nil
	}
	path, err := s.file("session-", slot, ".json")
	if err != nil {
		return err
	}
	raw, err := json.Marshal(in)
	if err == nil {
		err = writeAtomic(path, raw)
	}
	if err != nil {
		return fmt.Errorf("save sign-in: %w", err)
	}
	return nil
}

func (s localState) ForgetSignIn(slot string) error {
	if slot == "" {
		return nil
	}
	path, err := s.file("session-", slot, ".json")
	if err != nil {
		return err
	}
	if err := removeIfExists(path); err != nil {
		return fmt.Errorf("forget sign-in: %w", err)
	}
	return nil
}

// AlertsOn reports user's saved choice; alerts are on unless turned off.
func (s localState) AlertsOn(user string) bool {
	path, err := s.file("alerts-off-", user, "")
	if err != nil {
		return true
	}
	_, err = os.Stat(path)
	return err != nil
}

// SaveAlertsOn records the choice as a marker file that exists while alerts are off.
func (s localState) SaveAlertsOn(user string, on bool) error {
	path, err := s.file("alerts-off-", user, "")
	if err == nil {
		if on {
			err = removeIfExists(path)
		} else {
			err = writeAtomic(path, nil)
		}
	}
	if err != nil {
		return fmt.Errorf("save alerts setting: %w", err)
	}
	return nil
}

// AlertHistory is per account, so a new account starts with no alerts.
func (s localState) AlertHistory(user string) ([]savedAlert, error) {
	path, err := s.file("alert-history-", user, ".json")
	if err != nil {
		return nil, fmt.Errorf("saved alerts not loaded: %w", err)
	}
	var saved []savedAlert
	if _, err := readJSON(path, &saved); err != nil {
		return nil, fmt.Errorf("saved alerts not loaded: %w", err)
	}
	return saved, nil
}

func (s localState) SaveAlertHistory(user string, saved []savedAlert) error {
	path, err := s.file("alert-history-", user, ".json")
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(saved)
		if err == nil {
			err = writeAtomic(path, raw)
		}
	}
	if err != nil {
		return fmt.Errorf("save alerts: %w", err)
	}
	return nil
}
