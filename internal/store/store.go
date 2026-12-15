// Package store persists sessions, turns and their artifacts on disk under
// the user data directory using atomic writes.
package store

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// ErrNotFound is returned when a session or turn does not exist.
var ErrNotFound = errors.New("not found")

const (
	dirPerm  = 0o700
	filePerm = 0o600
)

// TurnStatus is the turn state machine.
type TurnStatus string

const (
	StatusRunning   TurnStatus = "running"
	StatusCompleted TurnStatus = "completed"
	StatusFailed    TurnStatus = "failed"
	StatusTimedOut  TurnStatus = "timed_out"
	StatusCancelled TurnStatus = "cancelled"
)

// Valid reports whether s is one of the five turn states.
func (s TurnStatus) Valid() bool {
	switch s {
	case StatusRunning, StatusCompleted, StatusFailed, StatusTimedOut, StatusCancelled:
		return true
	}
	return false
}

// Terminal reports whether the turn has ended.
func (s TurnStatus) Terminal() bool { return s != StatusRunning && s != "" }

// Session is the immutable identity plus mutable counters of a conversation.
type Session struct {
	ID                 string      `json:"session_id"`
	Label              string      `json:"label,omitempty"`
	Cwd                string      `json:"cwd"`
	Provider           string      `json:"provider"`
	Model              string      `json:"effective_model"`
	Depth              int         `json:"depth"`
	ParentSessionID    string      `json:"parent_session_id,omitempty"`
	MaxChildPermission policy.Tier `json:"max_child_permission"`
	DisableDelegation  bool        `json:"disable_delegation,omitempty"`
	ProviderSessionID  string      `json:"provider_session_id,omitempty"`
	TurnCount          int         `json:"turn_count"`
	CreatedAt          time.Time   `json:"created_at"`
	LastActivityAt     time.Time   `json:"last_activity_at"`
}

// Turn is one request/response round within a session.
type Turn struct {
	SessionID          string             `json:"session_id"`
	TurnID             string             `json:"turn_id"`
	TurnNumber         int                `json:"turn_number"`
	Status             TurnStatus         `json:"status"`
	FailureReason      errs.FailureReason `json:"failure_reason,omitempty"`
	FailureDetail      string             `json:"failure_detail,omitempty"`
	Provider           string             `json:"provider"`
	EffectiveModel     string             `json:"effective_model"`
	RequestedEffort    policy.Effort      `json:"requested_effort"`
	EffectiveEffort    policy.Effort      `json:"effective_effort"`
	Permissions        policy.Tier        `json:"permissions"`
	MaxChildPermission policy.Tier        `json:"max_child_permission"`
	Depth              int                `json:"depth"`
	ParentSessionID    string             `json:"parent_session_id,omitempty"`
	Cwd                string             `json:"cwd"`
	Command            []string           `json:"command,omitempty"`
	StdinFromPrompt    bool               `json:"stdin_from_prompt,omitempty"`
	TimeoutSeconds     int                `json:"timeout_seconds"`
	GraceMillis        int                `json:"grace_millis"`
	RunnerIdentity     string             `json:"runner_identity,omitempty"` // platform.ProcessIdentity of the runner
	RunnerPID          int                `json:"runner_pid,omitempty"`
	CLIPgid            int                `json:"cli_pgid,omitempty"`
	CLIIdentity        string             `json:"cli_identity,omitempty"` // platform.ProcessIdentity of the CLI leader
	StartedAt          time.Time          `json:"started_at"`
	EndedAt            *time.Time         `json:"ended_at,omitempty"`
	DurationMs         int64              `json:"duration_ms"`
	TranscriptPath     string             `json:"transcript_path"`
	OutputPath         string             `json:"output_path"`
	Stats              *provider.Stats    `json:"stats,omitempty"`
}

// Finish moves the turn to a terminal state and stamps its end and duration.
func (t *Turn) Finish(status TurnStatus, reason errs.FailureReason, detail string, now time.Time) {
	t.Status = status
	t.FailureReason = reason
	t.FailureDetail = detail
	t.EndedAt = &now
	t.DurationMs = now.Sub(t.StartedAt).Milliseconds()
}

// Progress is the runner's latest snapshot of a running turn.
type Progress struct {
	Snapshot  string    `json:"snapshot"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store is a handle on a data directory.
type Store struct {
	root string
}

// Open creates the directory layout under root.
func Open(root string) (*Store, error) {
	s := &Store{root: root}
	for _, d := range []string{root, s.sessionsDir(), s.cwdsDir()} {
		if err := os.MkdirAll(d, dirPerm); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// OpenReadOnly returns a handle on an existing data directory without creating
// anything; it is for read-only inspection.
func OpenReadOnly(root string) *Store { return &Store{root: root} }

// Root returns the data directory.
func (s *Store) Root() string { return s.root }

// NewSessionID returns 24 random hex characters.
func NewSessionID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ValidSessionID guards path construction against untrusted ids.
func ValidSessionID(id string) bool {
	if len(id) != 24 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// TurnID formats a turn id.
func TurnID(sid string, n int) string { return sid + "-" + strconv.Itoa(n) }

// ParseTurnID splits "<sid>-<n>".
func ParseTurnID(id string) (sid string, n int, err error) {
	i := strings.LastIndex(id, "-")
	if i < 0 {
		return "", 0, fmt.Errorf("malformed turn id %q", id)
	}
	n, err = strconv.Atoi(id[i+1:])
	if err != nil || n < 1 || strconv.Itoa(n) != id[i+1:] || !ValidSessionID(id[:i]) {
		return "", 0, fmt.Errorf("malformed turn id %q", id)
	}
	return id[:i], n, nil
}

// Paths.

func (s *Store) sessionsDir() string          { return filepath.Join(s.root, "sessions") }
func (s *Store) SessionDir(sid string) string { return filepath.Join(s.sessionsDir(), sid) }
func (s *Store) TurnDir(sid string, n int) string {
	return filepath.Join(s.SessionDir(sid), "turns", strconv.Itoa(n))
}
func (s *Store) PromptPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "prompt.txt")
}
func (s *Store) RawLogPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "raw.log")
}
func (s *Store) OutputPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "output.txt")
}
func (s *Store) activityPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "activity.jsonl")
}
func (s *Store) progressPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "progress.json")
}
func (s *Store) cancelPath(sid string, n int) string {
	return filepath.Join(s.TurnDir(sid, n), "cancel")
}

// CwdHash is the directory name for a canonical cwd.
func CwdHash(cwd string) string {
	h := sha256.Sum256([]byte(cwd))
	return hex.EncodeToString(h[:])
}

func (s *Store) cwdsDir() string          { return filepath.Join(s.root, "cwds") }
func (s *Store) cwdDir(cwd string) string { return filepath.Join(s.cwdsDir(), CwdHash(cwd)) }

// WriteFileAtomic writes data via a temp file in the same directory, fsync
// and rename.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, filePerm)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return json.Unmarshal(b, v)
}

// Sessions.

// CreateSession makes the session directory (and its lock file's parent).
func (s *Store) CreateSession(sid string) error {
	return os.MkdirAll(filepath.Join(s.SessionDir(sid), "turns"), dirPerm)
}

// SaveSession atomically writes session.json.
func (s *Store) SaveSession(sess Session) error {
	return writeJSON(filepath.Join(s.SessionDir(sess.ID), "session.json"), sess)
}

// LoadSession reads session.json; ErrNotFound when absent.
func (s *Store) LoadSession(sid string) (Session, error) {
	if !ValidSessionID(sid) {
		return Session{}, ErrNotFound
	}
	var sess Session
	err := readJSON(filepath.Join(s.SessionDir(sid), "session.json"), &sess)
	return sess, err
}

// ListSessionIDs returns every session directory name.
func (s *Store) ListSessionIDs() ([]string, error) {
	ents, err := os.ReadDir(s.sessionsDir())
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() && ValidSessionID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// AddCwdIndex records the session under its cwd.
func (s *Store) AddCwdIndex(cwd, sid string) error {
	d := filepath.Join(s.cwdDir(cwd), "sessions")
	if err := os.MkdirAll(d, dirPerm); err != nil {
		return err
	}
	if err := WriteFileAtomic(filepath.Join(s.cwdDir(cwd), "cwd"), []byte(cwd), filePerm); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d, sid), nil, filePerm)
}

// RemoveCwdIndex deletes the session's marker.
func (s *Store) RemoveCwdIndex(cwd, sid string) {
	os.Remove(filepath.Join(s.cwdDir(cwd), "sessions", sid))
}

// SessionIDsByCwd lists marker ids for a canonical cwd.
func (s *Store) SessionIDsByCwd(cwd string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.cwdDir(cwd), "sessions"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if ValidSessionID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// RemoveSession deletes the session directory and its cwd marker.
func (s *Store) RemoveSession(sess Session) error {
	s.RemoveCwdIndex(sess.Cwd, sess.ID)
	return s.RemoveSessionDir(sess.ID)
}

// RemoveSessionDir deletes a session directory and everything in it.
func (s *Store) RemoveSessionDir(sid string) error {
	return os.RemoveAll(s.SessionDir(sid))
}

// SessionDirAge returns how long ago the session directory was last modified.
func (s *Store) SessionDirAge(sid string) (time.Duration, error) {
	st, err := os.Stat(s.SessionDir(sid))
	if err != nil {
		return 0, err
	}
	return time.Since(st.ModTime()), nil
}

// RemoveDanglingCwdMarkers deletes every cwd marker whose session directory
// no longer exists. The cwd directories and their write locks stay.
func (s *Store) RemoveDanglingCwdMarkers() {
	cwds, err := os.ReadDir(s.cwdsDir())
	if err != nil {
		return
	}
	for _, c := range cwds {
		dir := filepath.Join(s.cwdsDir(), c.Name(), "sessions")
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if _, err := os.Stat(s.SessionDir(e.Name())); errors.Is(err, fs.ErrNotExist) {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// Turns.

// PrepareTurn creates the turn directory.
func (s *Store) PrepareTurn(sid string, n int) error {
	return os.MkdirAll(s.TurnDir(sid, n), dirPerm)
}

// SaveTurn atomically writes turn.json.
func (s *Store) SaveTurn(t Turn) error {
	return writeJSON(filepath.Join(s.TurnDir(t.SessionID, t.TurnNumber), "turn.json"), t)
}

// LoadTurn reads turn.json; ErrNotFound when absent.
func (s *Store) LoadTurn(sid string, n int) (Turn, error) {
	if !ValidSessionID(sid) || n < 1 {
		return Turn{}, ErrNotFound
	}
	var t Turn
	err := readJSON(filepath.Join(s.TurnDir(sid, n), "turn.json"), &t)
	return t, err
}

// WritePrompt stores the prompt text.
func (s *Store) WritePrompt(sid string, n int, prompt string) error {
	return WriteFileAtomic(s.PromptPath(sid, n), []byte(prompt), filePerm)
}

// OpenRawLog opens the turn's raw.log for appending.
func (s *Store) OpenRawLog(sid string, n int) (*os.File, error) {
	return os.OpenFile(s.RawLogPath(sid, n), os.O_CREATE|os.O_WRONLY|os.O_APPEND, filePerm)
}

// OpenActivityLog opens the turn's activity.jsonl for appending.
func (s *Store) OpenActivityLog(sid string, n int) (*os.File, error) {
	return os.OpenFile(s.activityPath(sid, n), os.O_CREATE|os.O_WRONLY|os.O_APPEND, filePerm)
}

// ReadActivity returns the complete lines after offset and the offset after the last complete line.
// A missing file returns (nil, offset, nil). A malformed line is skipped but consumed.
func (s *Store) ReadActivity(sid string, n int, offset int64) ([]provider.Activity, int64, error) {
	if !ValidSessionID(sid) || n < 1 {
		return nil, offset, ErrNotFound
	}
	if offset < 0 {
		offset = 0
	}
	f, err := os.Open(s.activityPath(sid, n))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, offset, nil
	}
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.NewSectionReader(f, offset, math.MaxInt64-offset))
	if err != nil {
		return nil, offset, err
	}
	var out []provider.Activity
	next := offset
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := data[:i]
		data = data[i+1:]
		next += int64(i) + 1
		var a provider.Activity
		if json.Unmarshal(line, &a) == nil {
			out = append(out, a)
		}
	}
	return out, next, nil
}

// ReadPromptHead returns at most max bytes from the start of prompt.txt ("" if missing).
func (s *Store) ReadPromptHead(sid string, n int, max int) string {
	if !ValidSessionID(sid) || n < 1 || max <= 0 {
		return ""
	}
	f, err := os.Open(s.PromptPath(sid, n))
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, max)
	k, _ := io.ReadFull(f, buf)
	buf = buf[:k]
	if k == max {
		buf = trimIncompleteUTF8(buf)
	}
	return string(buf)
}

// WriteOutput atomically writes the turn's clean output.txt.
func (s *Store) WriteOutput(sid string, n int, text string) error {
	return WriteFileAtomic(s.OutputPath(sid, n), []byte(text), filePerm)
}

// SaveProgress atomically writes progress.json.
func (s *Store) SaveProgress(sid string, n int, p Progress) error {
	return writeJSON(s.progressPath(sid, n), p)
}

// LoadProgress returns the snapshot text, empty when none was written.
func (s *Store) LoadProgress(sid string, n int) string {
	var p Progress
	if readJSON(s.progressPath(sid, n), &p) != nil {
		return ""
	}
	return p.Snapshot
}

// SetCancelMarker records that cancellation was requested.
func (s *Store) SetCancelMarker(sid string, n int) error {
	return os.WriteFile(s.cancelPath(sid, n), nil, filePerm)
}

// Cancelled reports whether a cancel marker exists.
func (s *Store) Cancelled(sid string, n int) bool {
	_, err := os.Stat(s.cancelPath(sid, n))
	return err == nil
}

// OutputSlice is a byte range of a turn's clean output.
type OutputSlice struct {
	Content    string `json:"content"`
	NextOffset int64  `json:"next_offset"`
	TotalBytes int64  `json:"total_bytes"`
	Truncated  bool   `json:"truncated"`
}

// ReadOutput reads up to max bytes of output.txt from offset. A missing
// output file reads as empty. When truncated, trailing incomplete UTF-8 runes
// are trimmed so each slice ends on a valid rune boundary and consecutive
// slices reassemble losslessly.
func (s *Store) ReadOutput(sid string, n int, offset int64, max int) (OutputSlice, error) {
	if !ValidSessionID(sid) || n < 1 {
		return OutputSlice{}, ErrNotFound
	}
	if offset < 0 || max < 0 {
		return OutputSlice{}, fmt.Errorf("offset and max must not be negative")
	}
	f, err := os.Open(s.OutputPath(sid, n))
	if errors.Is(err, fs.ErrNotExist) {
		return OutputSlice{}, nil
	}
	if err != nil {
		return OutputSlice{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return OutputSlice{}, err
	}
	total := st.Size()
	if offset >= total {
		return OutputSlice{NextOffset: total, TotalBytes: total}, nil
	}
	n64 := total - offset
	if int64(max) < n64 {
		n64 = int64(max)
	}
	buf := make([]byte, n64)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return OutputSlice{}, err
	}
	if offset+int64(len(buf)) < total {
		buf = trimIncompleteUTF8(buf)
	}
	next := offset + int64(len(buf))
	return OutputSlice{Content: string(buf), NextOffset: next, TotalBytes: total, Truncated: next < total}, nil
}

// trimIncompleteUTF8 backs up past a trailing incomplete UTF-8 rune so
// truncated slices never split a valid character. Returns buf unchanged if
// trimming would make no forward progress (e.g. max < rune length) or if the
// trailing bytes are not a UTF-8 lead sequence.
func trimIncompleteUTF8(buf []byte) []byte {
	n := len(buf)
	for back := 1; back < utf8.UTFMax && back < n; back++ {
		i := n - back
		if utf8.RuneStart(buf[i]) {
			if !utf8.FullRune(buf[i:]) {
				return buf[:i]
			}
			return buf
		}
	}
	return buf
}
