package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSimulatorReuse(t *testing.T) {
	if simulatorReuse(true) != nil {
		t.Error("--fresh must turn reuse off")
	}
}

// A simulator that is left running takes a lot of memory until the expirer shuts it down. The
// expirer has to survive axe, the terminal and the current directory.
func TestExpirerShutsTheSimulatorDown(t *testing.T) {
	emptyDirectory(t)
	home := t.TempDir() // the expirer runs in another directory
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+":/bin:/usr/bin")
	t.Setenv(runAsAxe, "1")
	set := filepath.Join(home, "Library/Developer/axe/Simulator Devices")
	writeFile(t, filepath.Join(set, "UDID-1.idle"), time.Now().Add(-time.Minute).Format(time.RFC3339Nano))
	log := filepath.Join(home, "log")
	xcrun := filepath.Join(home, "xcrun")
	writeFile(t, xcrun, `#!/bin/sh
echo "$@" > '`+log+`.new'
echo "$PWD" $PPID $(ps -o pgid= -p $PPID) >> '`+log+`.new'
mv '`+log+`.new' '`+log+`'
`)
	if err := os.Chmod(xcrun, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := simulatorReuse(false).StartExpirer("UDID-1"); err != nil {
		t.Fatal(err)
	}
	var data []byte
	for deadline := time.Now().Add(20 * time.Second); len(data) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the simulator still runs")
		}
		data, _ = os.ReadFile(log)
	}
	command, process, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if want := "simctl --set " + set + " shutdown UDID-1"; command != want {
		t.Errorf("command = %q, want %q", command, want)
	}
	if fields := strings.Fields(process); len(fields) != 3 || fields[0] != "/" || fields[1] != fields[2] {
		t.Errorf("directory, process and process group of the expirer = %q, want / and a group of its own", fields)
	}
	// Wait for its end, because it still writes to the directory of this test.
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(set, "UDID-1.idle")); os.IsNotExist(err) {
			return
		}
	}
	t.Error("the simulator still counts as idle")
}
