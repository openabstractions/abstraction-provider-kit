package engineproc

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// Log makes an engine's output records of the provider that launched it
// (KIT-P2): each line the engine writes on stdout or stderr is one INFO
// record on the provider's own logger, with the message "engine output" and
// the line under output.private, which reaches only the provider and the
// person's own log viewer (logging LOG-P12). Engine output carries prompts
// and request bodies; no record carries a line anywhere else. Log also keeps
// the end of the output for the exit record and writes no file. One Log
// serves one engine start; Spec.Log hands it to Start.
type Log struct {
	logger  *slog.Logger
	program string
	launch  string
	pid     atomic.Int64

	mu sync.Mutex
	// tail is the end of the output, at most TailBytes, for the exit record
	// (logging LOG-S18, ruling A8: the launcher records the stderr tail);
	// cut says older output was dropped from its front.
	tail []byte
	cut  bool
}

// TailBytes and TailLines bound the output an exit record carries.
const (
	TailBytes = 16 << 10
	TailLines = 200
)

// lineBytes cuts one engine line in its record, as the runtime cuts a line
// of a provider it launched; the logging service cuts records again.
const lineBytes = 4 << 10

// The attribute keys of an engine output record. The stream, program, pid
// and launch keys are the runtime's for a launched provider's output
// (serve/provider_output.go); output.private carries the line (LOG-P12).
const (
	attrOutputStream  = "output.stream"
	attrOutputProgram = "output.program"
	attrOutputPID     = "output.pid"
	attrOutputLaunch  = "output.launch"
	attrOutputPrivate = "output.private"
)

// engineOutputMsg is every engine output record's message. It carries
// nothing from the line.
const engineOutputMsg = "engine output"

// NewLog is the Log of one start of the engine at program, writing its
// records on logger, the provider's own. A nil logger keeps only the tail.
// Each Log names its start with a fresh launch id.
func NewLog(logger *slog.Logger, program string) *Log {
	var id [8]byte
	//unchecked: crypto/rand.Read never fails on supported platforms (Go 1.24)
	rand.Read(id[:])
	return &Log{logger: logger, program: program, launch: hex.EncodeToString(id[:])}
}

// Tail is the last lines the engine wrote, at most TailLines and TailBytes,
// starting on a whole line when the buffer was cut.
func (l *Log) Tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := string(l.tail)
	if l.cut {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	text = strings.TrimRight(text, "\r\n")
	lines := strings.Split(text, "\n")
	if len(lines) > TailLines {
		lines = lines[len(lines)-TailLines:]
	}
	return strings.Join(lines, "\n")
}

// started names the process the lines come from.
func (l *Log) started(pid int) { l.pid.Store(int64(pid)) }

// keep appends one line to the tail.
func (l *Log) keep(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := line + "\n"
	if len(p) >= TailBytes {
		l.tail = append(l.tail[:0], p[len(p)-TailBytes:]...)
		l.cut = true
		return
	}
	if over := len(l.tail) + len(p) - TailBytes; over > 0 {
		l.tail = l.tail[:copy(l.tail, l.tail[over:])]
		l.cut = true
	}
	l.tail = append(l.tail, p...)
}

// line records one line of stream, already cut to lineBytes.
func (l *Log) line(stream, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	l.keep(text)
	if l.logger == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String(attrOutputStream, stream),
		slog.String(attrOutputProgram, l.program),
		slog.String(attrOutputLaunch, l.launch),
	}
	if pid := l.pid.Load(); pid > 0 {
		attrs = append(attrs, slog.String(attrOutputPID, strconv.FormatInt(pid, 10)))
	}
	attrs = append(attrs, slog.String(attrOutputPrivate, text))
	l.logger.LogAttrs(context.Background(), slog.LevelInfo, engineOutputMsg, attrs...)
}

// cutLine is one line as its record carries it: no line ending, at most
// lineBytes, and a line cut short, as cut says the reader did, ends on a
// character boundary.
func cutLine(p []byte, cut bool) string {
	text := strings.TrimRight(string(p), "\r\n")
	if len(text) > lineBytes {
		text, cut = text[:lineBytes], true
	}
	if !cut {
		return text
	}
	for i := 0; i < utf8.UTFMax && len(text) > 0; i++ {
		if r, size := utf8.DecodeLastRuneInString(text); r != utf8.RuneError || size != 1 {
			break
		}
		text = text[:len(text)-1]
	}
	return text
}

// drain reads one stream of the engine to its end: each line becomes a
// record, and every byte read also goes to out, when set, under mu, which
// both streams share. A line past lineBytes is recorded cut there and its
// rest, up to the next newline, is not recorded: the reader never stops on
// a long line, and a credential straddling the cut never becomes a record
// of its own the service cannot recognise.
func (l *Log) drain(read io.Reader, stream string, out io.Writer, mu *sync.Mutex) {
	reader := bufio.NewReaderSize(read, lineBytes)
	skipping := false
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(chunk) > 0 && out != nil {
			mu.Lock()
			//unchecked: a provider's tap that fails to take a line leaves the record and the engine's pipe draining
			out.Write(chunk)
			mu.Unlock()
		}
		switch {
		case err == nil:
			if !skipping {
				l.line(stream, cutLine(chunk, false))
			}
			skipping = false
		case errors.Is(err, bufio.ErrBufferFull):
			if !skipping {
				l.line(stream, cutLine(chunk, true))
			}
			skipping = true
		default:
			// A last line with no line ending may stop inside a character.
			if len(chunk) > 0 && !skipping {
				l.line(stream, cutLine(chunk, true))
			}
			return
		}
	}
}

// logStreams are the pipes an engine writes its stdout and stderr to when
// its provider keeps a Log: one per stream, so each record names its
// stream. stdout is nil when the engine's protocol takes its stdout.
type logStreams struct {
	stdout, stderr         *os.File
	stdoutRead, stderrRead *os.File
}

// openLogStreams makes the pipes; withStdout is false when the engine's
// stdout is its protocol pipe.
func openLogStreams(withStdout bool) (*logStreams, error) {
	s := &logStreams{}
	var err error
	if s.stderrRead, s.stderr, err = os.Pipe(); err != nil {
		return nil, err
	}
	if withStdout {
		if s.stdoutRead, s.stdout, err = os.Pipe(); err != nil {
			s.closeChild()
			s.closeRead()
			return nil, err
		}
	}
	return s, nil
}

// closeChild closes this provider's copies of the child's ends, so the
// readers end once the engine and every process holding them has exited.
func (s *logStreams) closeChild() {
	for _, f := range []*os.File{s.stdout, s.stderr} {
		if f != nil {
			//unchecked: the child holds its own copy; closing ours only lets the reader see the end
			f.Close()
		}
	}
}

// closeRead closes the read ends of a start that failed.
func (s *logStreams) closeRead() {
	for _, f := range []*os.File{s.stdoutRead, s.stderrRead} {
		if f != nil {
			//unchecked: nothing was read from a start that failed
			f.Close()
		}
	}
}

// drain names the started process in log and reads both streams into it,
// and into out when set. The returned channel closes once both have ended.
func (s *logStreams) drain(log *Log, pid int, out io.Writer) <-chan struct{} {
	log.started(pid)
	done := make(chan struct{})
	var mu sync.Mutex
	var readers sync.WaitGroup
	for _, r := range []struct {
		file   *os.File
		stream string
	}{{s.stdoutRead, "stdout"}, {s.stderrRead, "stderr"}} {
		if r.file == nil {
			continue
		}
		readers.Add(1)
		go func(file *os.File, stream string) {
			defer readers.Done()
			defer file.Close()
			log.drain(file, stream, out, &mu)
		}(r.file, r.stream)
	}
	go func() {
		readers.Wait()
		close(done)
	}()
	return done
}
