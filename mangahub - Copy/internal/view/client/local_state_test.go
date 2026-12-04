package client

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func tempLocal(t *testing.T) (localState, string) {
	dir := t.TempDir()
	return localState{root: func() (string, error) { return dir, nil }}, filepath.Join(dir, "mangahub")
}

func TestLocalStateSignInPerSlotUntilForgotten(t *testing.T) {
	s, _ := tempLocal(t)
	if _, found, err := s.SignIn("tab"); found || err != nil {
		t.Fatalf("fresh dir: found=%v err=%v", found, err)
	}
	if err := s.SaveSignIn("tab", savedSignIn{"rhea", "t1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSignIn("tab", savedSignIn{"rhea", "t2"}); err != nil { // overwrite in place
		t.Fatal(err)
	}
	got, found, err := s.SignIn("tab")
	if err != nil || !found || got != (savedSignIn{"rhea", "t2"}) {
		t.Fatalf("SignIn = %+v %v %v", got, found, err)
	}
	if _, found, _ := s.SignIn("Tab"); found {
		t.Fatal("slot names differing only in case must not share a file")
	}
	if err := s.ForgetSignIn("tab"); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetSignIn("tab"); err != nil {
		t.Fatalf("forgetting twice: %v", err)
	}
	if _, found, _ := s.SignIn("tab"); found {
		t.Fatal("still signed in after ForgetSignIn")
	}
}

func TestLocalStateEmptySlotKeepsNothing(t *testing.T) {
	s, dir := tempLocal(t)
	if err := s.SaveSignIn("", savedSignIn{"rhea", "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty slot wrote to disk: %v", err)
	}
}

func TestLocalStateAlertsOnByDefault(t *testing.T) {
	s, _ := tempLocal(t)
	if !s.AlertsOn("rhea") {
		t.Fatal("alerts must default to on")
	}
	if err := s.SaveAlertsOn("rhea", false); err != nil {
		t.Fatal(err)
	}
	if s.AlertsOn("rhea") || !s.AlertsOn("other") {
		t.Fatal("off must be per account")
	}
	if err := s.SaveAlertsOn("rhea", true); err != nil {
		t.Fatal(err)
	}
	if !s.AlertsOn("rhea") {
		t.Fatal("turning back on did not stick")
	}
}

func TestLocalStateAlertHistoryRoundTripAndLeavesNoTempFiles(t *testing.T) {
	s, dir := tempLocal(t)
	if got, err := s.AlertHistory("rhea"); got != nil || err != nil {
		t.Fatalf("fresh history = %v, %v", got, err)
	}
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	want := []savedAlert{{MangaID: "one-piece", Title: "One Piece", Chapter: 1101, At: at}}
	if err := s.SaveAlertHistory("rhea", want); err != nil {
		t.Fatal(err)
	}
	got, err := s.AlertHistory("rhea")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("AlertHistory = %v, %v", got, err)
	}
	if other, _ := s.AlertHistory("other"); other != nil {
		t.Fatalf("other account sees %v", other)
	}
	tmp, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(tmp) != 0 {
		t.Fatalf("temp files left: %v", tmp)
	}
}

func TestLocalStateCorruptHistoryIsAnError(t *testing.T) {
	s, _ := tempLocal(t)
	path, err := s.file("alert-history-", "rhea", ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(path, []byte("{half")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.AlertHistory("rhea"); got != nil || err == nil || !strings.Contains(err.Error(), "saved alerts not loaded") {
		t.Fatalf("AlertHistory = %v, %v", got, err)
	}
}

func TestLocalStateNoSettingsDirectory(t *testing.T) {
	s := localState{root: func() (string, error) { return "", errors.New("no home") }}
	if err := s.SaveSignIn("tab", savedSignIn{}); err == nil || !strings.Contains(err.Error(), "no settings directory") {
		t.Fatalf("SaveSignIn err = %v", err)
	}
	if !s.AlertsOn("rhea") {
		t.Fatal("alerts must stay on when the choice cannot be read")
	}
}
