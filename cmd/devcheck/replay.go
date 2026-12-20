package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
)

type trace struct {
	Rules      string
	Initial    string
	Generation int
	Steps      []struct {
		MS         int64
		Action     string
		Observed   int
		State      string
		Generation int
		Journal    string
		Branch     string
	}
}

func replayFile(args []string, out, errs io.Writer) int {
	if len(args) != 2 || args[0] != "-file" {
		fmt.Fprintln(errs, "devcheck replay -file TRACE.json")
		return 2
	}
	f, e := os.Open(args[1])
	if e != nil {
		fmt.Fprintln(errs, "cannot open trace")
		return 2
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if e != nil || len(raw) > 1<<20 {
		fmt.Fprintln(errs, "invalid trace size")
		return 2
	}
	var t trace
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&t) != nil || d.Decode(new(any)) != io.EOF || t.Rules != "session-v1" || len(t.Steps) == 0 || t.Initial != session.NormalizeState(t.Initial) || t.Generation < 0 {
		fmt.Fprintln(errs, "invalid trace")
		return 2
	}
	snap := session.Snapshot{State: t.Initial, Generation: t.Generation}
	var elapsed int64
	for i, s := range t.Steps {
		if s.MS < elapsed || s.MS > 86400000 || s.Observed < 0 {
			fmt.Fprintf(errs, "invalid input step %d\n", i+1)
			return 2
		}
		elapsed = s.MS
		journal, branch := "", ""
		switch s.Action {
		case "stop":
			branch = session.DecideStop(snap.State).Branch
			if branch == session.StopProceed {
				snap.State = session.Stopping
			}
		case "recover":
			if v := session.DecideRecover(snap.State); v != "" {
				snap.State = v
			}
		case "panic":
			snap.State, _ = session.DecidePanic(snap.State)
		case session.CmdStart, session.CmdRestart, session.ObsWorkerReady, session.ObsReadyTimeout, session.ObsOutcomeLost, session.ObsIntentFailed, session.ObsWorkerExit, session.ObsCancelled:
			result := session.DecideStart(snap, session.StartCommand{Kind: s.Action, ObsGen: s.Observed}, time.UnixMilli(s.MS))
			if result.State == session.Starting {
				snap.Generation++
			}
			if result.State != "" {
				snap.State = result.State
			}
			journal = result.Journal
		default:
			fmt.Fprintf(errs, "invalid action step %d\n", i+1)
			return 2
		}
		if snap.State != s.State || snap.Generation != s.Generation || journal != s.Journal || branch != s.Branch {
			fmt.Fprintf(errs, "session-v1 step %d rule %s: state=%s generation=%d journal=%s branch=%s\n", i+1, s.Action, snap.State, snap.Generation, journal, branch)
			return 1
		}
	}
	fmt.Fprintf(out, "session-v1 PASS (%d steps)\n", len(t.Steps))
	return 0
}
