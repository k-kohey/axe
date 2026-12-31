package main

import "testing"

func TestExpireCommand_Exists(t *testing.T) {
	cmd, args, err := rootCmd.Find(append(expireCommand, "UDID-1"))
	if err != nil {
		t.Fatal(err)
	}
	if cmd != simulatorExpireCmd || len(args) != 1 || args[0] != "UDID-1" {
		t.Errorf("Find() = %s %v, want the expire command with the UDID", cmd.CommandPath(), args)
	}
}

func TestSimulatorReuse(t *testing.T) {
	if simulatorReuse(true) != nil {
		t.Error("--fresh must turn reuse off")
	}
	if reuse := simulatorReuse(false); reuse == nil || reuse.StartExpirer == nil {
		t.Error("without --fresh, idle simulators need an expirer")
	}
}

func TestFreshFlag_Defaults(t *testing.T) {
	// Screenshots of a report must not depend on what ran before.
	if got := previewReportCmd.Flags().Lookup("fresh").DefValue; got != "true" {
		t.Errorf("report --fresh defaults to %s, want true", got)
	}
}
