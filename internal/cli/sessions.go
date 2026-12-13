package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const timeFormat = "2006-01-02 15:04:05"

// logSlice is how much output logs reads per call when printing a whole turn.
const logSlice = 1 << 20

func validStatus(s store.TurnStatus) bool {
	switch s {
	case store.StatusRunning, store.StatusCompleted, store.StatusFailed, store.StatusTimedOut, store.StatusCancelled:
		return true
	}
	return false
}

// sessionRow is the JSON form of a listed session.
type sessionRow struct {
	store.Session
	LatestStatus store.TurnStatus `json:"latest_status"`
}

func runSessions(args []string, reg provider.Registry) int {
	fs := newFlagSet("sessions")
	cwd := fs.String("cwd", "", "only sessions of this working directory")
	status := fs.String("status", "", "only sessions whose latest turn has this status")
	prov := fs.String("provider", "", "only sessions of this provider")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	if *status != "" && !validStatus(store.TurnStatus(*status)) {
		return usageErr("--status must be one of running, completed, failed, timed_out, cancelled")
	}
	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	list, err := eng.ListSessions(ctx, engine.ListFilter{Cwd: *cwd, Status: store.TurnStatus(*status), Provider: *prov})
	if err != nil {
		if errs.CodeOf(err) == errs.CodeInvalidRequest {
			return usageErr("%v", err)
		}
		return failure("%v", err)
	}
	if *asJSON {
		rows := make([]sessionRow, 0, len(list))
		for _, s := range list {
			rows = append(rows, sessionRow{Session: s.Session, LatestStatus: s.LatestStatus})
		}
		return printJSON(rows)
	}
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tPROVIDER\tMODEL\tSTATUS\tTURNS\tLAST ACTIVITY\tCWD\tLABEL")
	for _, s := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n", s.Session.ID, s.Session.Provider, s.Session.Model,
			s.LatestStatus, s.Session.TurnCount, s.Session.LastActivityAt.Local().Format(timeFormat), s.Session.Cwd, s.Session.Label)
	}
	tw.Flush()
	return exitOK
}

func printJSON(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return failure("%v", err)
	}
	return exitOK
}

func runLogs(args []string, reg provider.Registry) int {
	fs := newFlagSet("logs")
	turn := fs.Int("turn", 0, "only this turn number")
	offset := fs.Int64("offset", 0, "byte offset of one output slice (needs --turn)")
	maxBytes := fs.Int("max-bytes", 0, "size of one output slice (needs --turn)")
	raw := fs.Bool("raw", false, "print the CLI's raw log instead of the clean output")
	pos, err := parseArgs(fs, args, 1)
	if err != nil {
		return parseExit(err)
	}
	sid := pos[0]
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	paged := set["offset"] || set["max-bytes"]
	switch {
	case !store.ValidSessionID(sid):
		return usageErr("malformed session id %q", sid)
	case set["turn"] && *turn < 1:
		return usageErr("--turn must be at least 1")
	case *offset < 0 || *maxBytes < 0:
		return usageErr("--offset and --max-bytes must not be negative")
	case paged && !set["turn"]:
		return usageErr("--offset and --max-bytes need --turn")
	case paged && *raw:
		return usageErr("--raw cannot be combined with --offset or --max-bytes")
	}
	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := eng.GetSession(ctx, sid)
	if err != nil {
		return failure("%v", err)
	}
	turns := d.Turns
	if set["turn"] {
		if *turn > len(turns) {
			return failure("not_found: turn %d not found (session has %d)", *turn, len(turns))
		}
		turns = turns[*turn-1 : *turn]
	}
	if paged {
		t := turns[0]
		sl, err := eng.ReadOutput(ctx, engine.ReadRequest{SessionID: sid, TurnID: t.TurnID, Offset: *offset, MaxBytes: *maxBytes})
		if err != nil {
			return failure("%v", err)
		}
		fmt.Print(sl.Content)
		fmt.Fprintf(os.Stderr, "next_offset=%d total_bytes=%d\n", sl.NextOffset, sl.TotalBytes)
		return exitOK
	}
	s := d.Session
	fmt.Printf("session %s\nprovider: %s  model: %s  turns: %d\ncwd: %s\n", s.ID, s.Provider, s.Model, s.TurnCount, s.Cwd)
	if s.Label != "" {
		fmt.Printf("label: %s\n", s.Label)
	}
	for _, t := range turns {
		printTurnHeader(eng, t)
		var err error
		if *raw {
			err = copyRaw(t.TranscriptPath)
		} else {
			err = copyOutput(ctx, eng, t)
		}
		if err != nil {
			return failure("%v", err)
		}
	}
	return exitOK
}

func printTurnHeader(eng *engine.Engine, t store.Turn) {
	fmt.Printf("\n== turn %s [%s] ==\n", t.TurnID, t.Status)
	fmt.Printf("model: %s  effort: %s  permissions: %s\n", t.EffectiveModel, t.EffectiveEffort, t.Permissions)
	fmt.Printf("started: %s  duration: %s\n", t.StartedAt.Local().Format(timeFormat), (time.Duration(t.DurationMs) * time.Millisecond).String())
	if t.FailureReason != "" {
		fmt.Printf("failure: %s %s\n", t.FailureReason, t.FailureDetail)
	}
	if t.Status == store.StatusRunning {
		if p := eng.LoadProgress(t.SessionID, t.TurnNumber); p != "" {
			fmt.Printf("progress: %s\n", p)
		}
	}
	fmt.Println()
}

// copyOutput prints a turn's whole clean output, slice by slice.
func copyOutput(ctx context.Context, eng *engine.Engine, t store.Turn) error {
	var off int64
	for {
		sl, err := eng.ReadOutput(ctx, engine.ReadRequest{SessionID: t.SessionID, TurnID: t.TurnID, Offset: off, MaxBytes: logSlice})
		if err != nil {
			return err
		}
		fmt.Print(sl.Content)
		if !sl.Truncated {
			return nil
		}
		off = sl.NextOffset
	}
}

func copyRaw(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("(no raw log)")
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(os.Stdout, f)
	return err
}

func runCancel(args []string, reg provider.Registry) int {
	fs := newFlagSet("cancel")
	noCascade := fs.Bool("no-cascade", false, "leave descendant turns running")
	pos, err := parseArgs(fs, args, 1)
	if err != nil {
		return parseExit(err)
	}
	req := engine.CancelRequest{NoCascade: *noCascade}
	if sid, _, perr := store.ParseTurnID(pos[0]); perr == nil {
		req.SessionID, req.TurnID = sid, pos[0]
	} else if store.ValidSessionID(pos[0]) {
		req.SessionID = pos[0]
	} else {
		return usageErr("%q is neither a session id nor a turn id", pos[0])
	}
	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	res, err := eng.CancelTurn(ctx, req)
	for _, t := range res.Turns {
		fmt.Printf("%s %s\n", t.TurnID, t.Status)
	}
	if err != nil {
		return failure("%v", err)
	}
	return exitOK
}

// parseOlderThan accepts a Go duration or a whole number of days ("30d").
func parseOlderThan(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		if n <= 0 {
			return 0, fmt.Errorf("duration %q must be positive", s)
		}
		if n > int(time.Duration(1<<63-1)/(24*time.Hour)) {
			return 0, fmt.Errorf("duration %q is too large", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

func runPrune(args []string, reg provider.Registry) int {
	fs := newFlagSet("prune")
	olderThan := fs.String("older-than", "", "remove sessions idle longer than this (e.g. 72h, 7d); default retention_days")
	session := fs.String("session", "", "remove only this session, whatever its age")
	dryRun := fs.Bool("dry-run", false, "report what would be removed")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	req := engine.PruneRequest{SessionID: *session, DryRun: *dryRun}
	switch {
	case *olderThan != "" && *session != "":
		return usageErr("--older-than and --session cannot be combined")
	case *session != "" && !store.ValidSessionID(*session):
		return usageErr("malformed session id %q", *session)
	case *olderThan != "":
		d, err := parseOlderThan(*olderThan)
		if err != nil {
			return usageErr("--older-than: %v", err)
		}
		if d <= 0 {
			return usageErr("--older-than must be positive")
		}
		req.OlderThan = d
	}
	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	res, err := eng.Prune(ctx, req)
	verb := "removed"
	if *dryRun {
		verb = "would remove"
	}
	for _, id := range res.Removed {
		fmt.Printf("%s %s\n", verb, id)
	}
	for _, id := range res.Skipped {
		fmt.Printf("skipped %s (a turn is running; run dom cancel %s first)\n", id, id)
	}
	if err != nil {
		return failure("%v", err)
	}
	if *session != "" && len(res.Skipped) > 0 {
		return exitFailure
	}
	return exitOK
}
