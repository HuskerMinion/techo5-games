package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Supervisor runs a Plan.
type Supervisor struct {
	Grace       time.Duration // SIGTERM to SIGKILL; 5 seconds if zero
	MaxRestarts int           // of Main; 3 if zero
	ReadyWait   time.Duration // for a Ready path; 20 seconds if zero
	RestartWait time.Duration // between restarts; 2 seconds if zero
	Log         *slog.Logger
	// OnStdin is given the write end of the stdin pipe of each Main started with Stdin (again after a
	// restart); the receiver closes it when done, and it is closed when that Main exits.
	OnStdin func(io.WriteCloser)
	// OnLine is given each line a Main started with Stdin writes to its standard output (RetroArch's
	// answers to commands); the output still goes to the log too.
	OnLine func(string)

	mu   sync.Mutex
	cur  *proc    // Main, while it runs
	next []string // Main's command line for its next start (Restart)
}

// Restart stops Main and starts it again at once with argv, not counted as a crash.
func (s *Supervisor) Restart(argv []string) {
	s.mu.Lock()
	s.next = argv
	pr := s.cur
	s.mu.Unlock()
	if pr != nil {
		go pr.stop(s.Grace)
	}
}

func (s *Supervisor) defaults() {
	if s.Grace == 0 {
		s.Grace = 5 * time.Second
	}
	if s.MaxRestarts == 0 {
		s.MaxRestarts = 3
	}
	if s.ReadyWait == 0 {
		s.ReadyWait = 20 * time.Second
	}
	if s.RestartWait == 0 {
		s.RestartWait = 2 * time.Second
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
}

// WritePlan creates the plan's directories and files.
func WritePlan(p Plan) error {
	for _, d := range p.Dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	for path, body := range p.Files {
		// The same files come out of each start: one already there as it should be is not written
		// again, so a start writes almost nothing to flash.
		if old, err := os.ReadFile(path); err == nil && string(old) == body {
			continue
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	for _, d := range p.Remove {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	for _, d := range p.Fresh {
		// What a crashed session left behind takes tmpfs space; each folder starts empty.
		if err := os.RemoveAll(d); err != nil {
			return err
		}
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Run writes the plan, starts the background processes, then Main, restarting Main when it exits
// until ctx is canceled or it has crashed more than MaxRestarts times. A background process that exits
// ends the session. On return everything has been stopped and the Fresh folders removed.
func (s *Supervisor) Run(ctx context.Context, p Plan) error {
	s.defaults()
	if err := WritePlan(p); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var started []*proc
	defer func() {
		stopAll(started, s.Grace)
		// The tmpfs folders are given back once nothing uses them: /tmp is small and shared.
		for _, d := range p.Fresh {
			os.RemoveAll(d)
		}
	}()
	bgDied := make(chan string, len(p.Background))
	for _, b := range p.Background {
		pr, err := s.start(b)
		if err != nil {
			return err
		}
		started = append(started, pr)
		go func(name string) {
			<-pr.done
			bgDied <- name
		}(b.Name)
		if err := s.waitReady(ctx, b, pr); err != nil {
			return err
		}
	}
	crashes := 0
	first := p.Main.Argv // what a crash restarts with (RetroArch's menu), not a Restart's game
	for {
		s.mu.Lock()
		if s.next != nil { // a Restart while Main was not running (waiting after a crash)
			p.Main.Argv, s.next = s.next, nil
		}
		s.mu.Unlock()
		pr, err := s.start(p.Main)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.cur = pr
		restarting := s.next != nil // a Restart while this one started: it found nothing to stop
		s.mu.Unlock()
		if restarting {
			go pr.stop(s.Grace)
		}
		if err := s.waitReady(ctx, p.Main, pr); err == nil {
			for _, a := range p.After {
				// The display's socket is there before its outputs are: a step that talks to them
				// (wlr-randr) is tried again for a few seconds.
				var err error
				for try := 0; try < 10 && ctx.Err() == nil; try++ {
					if err = runOnce(ctx, a); err == nil {
						break
					}
					select {
					case <-ctx.Done():
					case <-time.After(500 * time.Millisecond):
					}
				}
				if err != nil {
					s.Log.Error("session: a setup step failed", "step", a.Name, "err", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			stopAll(append([]*proc{pr}, started...), s.Grace)
			return nil
		case name := <-bgDied:
			stopAll(append([]*proc{pr}, started...), s.Grace)
			return fmt.Errorf("session: %s exited", name)
		case <-pr.done:
		}
		if ctx.Err() != nil {
			return nil
		}
		s.mu.Lock()
		next := s.next
		s.cur, s.next = nil, nil
		s.mu.Unlock()
		if next != nil {
			s.Log.Info("session: restarting", "proc", p.Main.Name)
			p.Main.Argv = next
			continue
		}
		p.Main.Argv = first
		crashes++
		s.Log.Error("session: exited", "proc", p.Main.Name, "err", pr.err, "crashes", crashes)
		if tail := lastLines(p.MainLog, crashLines); tail != "" {
			s.Log.Error("session: its last log lines", "proc", p.Main.Name, "log", tail)
		}
		if crashes > s.MaxRestarts {
			return fmt.Errorf("session: %s crashed %d times, giving up", p.Main.Name, crashes)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.RestartWait):
		}
	}
}

type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	once sync.Once
}

func (s *Supervisor) start(p Proc) (*proc, error) {
	if len(p.Argv) == 0 {
		return nil, errors.New("session: empty command")
	}
	if p.Ready != "" {
		// A socket left by a session that did not end cleanly (a crash, a power cut) would pass
		// for this one's before it is listening.
		os.Remove(p.Ready)
	}
	cmd := exec.Command(p.Argv[0], p.Argv[1:]...)
	cmd.Env = p.Env
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if p.Stdin && s.OnLine != nil {
		cmd.Stdout = &lineWriter{out: os.Stderr, fn: s.OnLine}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var w *os.File
	if p.Stdin {
		r, pw, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		cmd.Stdin, w = r, pw
		defer r.Close() // the child has its own copy once started
	}
	if err := cmd.Start(); err != nil {
		if w != nil {
			w.Close()
		}
		return nil, fmt.Errorf("session: starting %s: %w", p.Name, err)
	}
	if w != nil {
		if s.OnStdin != nil {
			s.OnStdin(w)
		} else {
			w.Close()
		}
	}
	pr := &proc{cmd: cmd, done: make(chan struct{})}
	go func() {
		pr.err = cmd.Wait()
		if w != nil {
			w.Close()
		}
		close(pr.done)
	}()
	return pr, nil
}

// stop sends SIGTERM to the process group, then SIGKILL after grace.
func (p *proc) stop(grace time.Duration) { stopAll([]*proc{p}, grace) }

// stopAll stops processes together: SIGTERM to every group at once, then SIGKILL to those left when
// grace is up, so the whole session is gone within grace (TECHO5 waits 500 ms for the screen).
func stopAll(ps []*proc, grace time.Duration) {
	var live []*proc
	for _, p := range ps {
		first := false
		p.once.Do(func() { first = true })
		if !first {
			continue // stopped already
		}
		select {
		case <-p.done:
			continue
		default:
		}
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
		live = append(live, p)
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	for i, p := range live {
		select {
		case <-p.done:
		case <-t.C:
			for _, q := range live[i:] {
				select {
				case <-q.done: // gone already: its pid may be someone else's now
				default:
					syscall.Kill(-q.cmd.Process.Pid, syscall.SIGKILL)
				}
			}
			for _, q := range live[i:] {
				<-q.done
			}
			return
		}
	}
}

func (s *Supervisor) waitReady(ctx context.Context, p Proc, pr *proc) error {
	if p.Ready == "" {
		return nil
	}
	deadline := time.After(s.ReadyWait)
	for {
		if _, err := os.Stat(p.Ready); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-pr.done:
			return fmt.Errorf("session: %s exited before it was ready", p.Name)
		case <-deadline:
			return fmt.Errorf("session: %s not ready after %s", p.Name, s.ReadyWait)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func runOnce(ctx context.Context, p Proc) error {
	cmd := exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...)
	cmd.Env = p.Env
	return cmd.Run()
}

// lineWriter passes what it is given on to out, and each whole line to fn.
type lineWriter struct {
	out io.Writer
	fn  func(string)
	buf []byte
}

// statusPrefix starts RetroArch's answers to GET_STATUS. It ends "GET_STATUS CONTENTLESS" with no
// newline, so an answer also ends where the next begins, and that one is taken whole at once.
const (
	statusPrefix      = "GET_STATUS "
	statusContentless = "GET_STATUS CONTENTLESS"
)

// Write passes each line on, and copies to out all but the status answers (asked every few
// seconds, they would fill the log).
func (l *lineWriter) Write(b []byte) (int, error) {
	l.buf = append(l.buf, b...)
	for len(l.buf) > 0 {
		end, skip := bytes.IndexByte(l.buf, '\n'), 1
		if i := bytes.Index(l.buf[1:], []byte(statusPrefix)); i >= 0 && (end < 0 || i+1 < end) {
			end, skip = i+1, 0
		}
		if end < 0 && bytes.Equal(l.buf, []byte(statusContentless)) {
			end, skip = len(l.buf), 0
		}
		if end < 0 {
			break
		}
		line := string(l.buf[:end])
		l.buf = l.buf[end+skip:]
		if !strings.HasPrefix(line, statusPrefix) {
			io.WriteString(l.out, line+"\n")
		}
		l.fn(line)
	}
	if len(l.buf) > 4096 { // a line that never ends is not an answer
		l.out.Write(l.buf)
		l.buf = l.buf[:0]
	}
	return len(b), nil
}

// crashLines is how many of a crashed Main's last log lines go into the add-on's log.
const crashLines = 40

// lastLines is the last n lines of the file at path ("" if there is none). Only its last 64 KB is read.
func lastLines(path string, n int) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const most = 64 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > most {
		f.Seek(fi.Size()-most, io.SeekStart)
	}
	b, _ := io.ReadAll(io.LimitReader(f, most))
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// LastLoaded is the core and game RetroArch's log at path says it loaded last ("" for each it does not
// name). The log is written line by line as RetroArch goes (log_to_file).
func LastLoaded(path string) (core, content string) {
	for _, l := range strings.Split(lastLines(path, 400), "\n") {
		if v, ok := quoted(l, "[Core] Loading dynamic libretro core from: "); ok {
			core = v
		} else if v, ok := quoted(l, "[Core] Using content: "); ok {
			content = v
		}
	}
	return core, content
}

// quoted is the quoted text after prefix in line, as RetroArch logs a path: prefix"path".
func quoted(line, prefix string) (string, bool) {
	i := strings.Index(line, prefix)
	if i < 0 {
		return "", false
	}
	rest, ok := strings.CutPrefix(line[i+len(prefix):], `"`)
	if !ok {
		return "", false
	}
	end := strings.LastIndex(rest, `"`)
	if end <= 0 {
		return "", false
	}
	return rest[:end], true
}
