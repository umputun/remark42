// Package lgr provides a simple logger with some extras. Primary way to log is Logf method.
// The logger's output can be customized in 2 ways:
//   - by setting individual formatting flags, i.e. lgr.New(lgr.Msec, lgr.CallerFunc)
//   - by passing formatting template, i.e. lgr.New(lgr.Format(lgr.Short))
//
// Leveled output works for messages based on text prefix, i.e. Logf("INFO some message") means INFO level.
// Debug and trace levels can be filtered based on lgr.Trace and lgr.Debug options.
// ERROR, FATAL and PANIC levels send to err as well. FATAL terminate caller application with os.Exit(1)
// and PANIC also prints stack trace.
package lgr

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"
)

var levels = []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "PANIC", "FATAL"}

const (
	// Short logging format
	Short = `{{.DT.Format "2006/01/02 15:04:05"}} {{.Level}} {{.Message}}`
	// WithMsec is a logging format with milliseconds
	WithMsec = `{{.DT.Format "2006/01/02 15:04:05.000"}} {{.Level}} {{.Message}}`
	// WithPkg is WithMsec logging format with caller package
	WithPkg = `{{.DT.Format "2006/01/02 15:04:05.000"}} {{.Level}} ({{.CallerPkg}}) {{.Message}}`
	// ShortDebug is WithMsec logging format with caller file and line
	ShortDebug = `{{.DT.Format "2006/01/02 15:04:05.000"}} {{.Level}} ({{.CallerFile}}:{{.CallerLine}}) {{.Message}}`
	// FuncDebug is WithMsec logging format with caller function
	FuncDebug = `{{.DT.Format "2006/01/02 15:04:05.000"}} {{.Level}} ({{.CallerFunc}}) {{.Message}}`
	// FullDebug is WithMsec logging format with caller file, line and function
	FullDebug = `{{.DT.Format "2006/01/02 15:04:05.000"}} {{.Level}} ({{.CallerFile}}:{{.CallerLine}} {{.CallerFunc}}) {{.Message}}`
)

var secretReplacement = []byte("******")

var (
	// match function names because source directories vary between builds
	reTraceDefault = regexp.MustCompile(`(?m)^.*github\.com/go-pkgz/lgr\.\(\*Logger\)\.(?:logf|Logf)\([^\n]*\n[^\n]*\n`)
	reTraceStd     = regexp.MustCompile(`.*/log/log\.go.*\n`)
)

// Logger provided simple logger with basic support of levels. Thread safe
type Logger struct {
	// set with Option calls
	stdout, stderr io.Writer    // destination writes for out and err
	sameStream     bool         // stdout and stderr are the same stream
	dbg            bool         // allows reporting for DEBUG level
	trace          bool         // allows reporting for TRACE and DEBUG levels
	callerFile     bool         // reports caller file with line number, i.e. foo/bar.go:89
	callerFunc     bool         // reports caller function name, i.e. bar.myFunc
	callerPkg      bool         // reports caller package name
	levelBraces    bool         // encloses level with [], i.e. [INFO]
	callerDepth    int          // how many stack frames to skip, relative to the real (reported) frame
	format         string       // layout template
	secrets        secretSet    // sub-strings to hide in this logger's output
	shared         *secretSet   // package-level secrets hidden in addition to own ones, nil for loggers made by New
	mapper         Mapper       // map (alter) output based on levels
	slogHandler    slog.Handler // optional slog handler to delegate logging

	// internal use
	now           nowFn
	fatal         panicFn
	msec          bool
	lock          sync.Mutex
	callerOn      bool
	levelBracesOn bool
	errorDump     bool
	templ         *template.Template
	reTrace       *regexp.Regexp
}

// can be redefined internally for testing
type nowFn func() time.Time
type panicFn func()

// layout holds all parts to construct the final message with template or with individual flags
type layout struct {
	DT         time.Time
	Level      string
	Message    string
	CallerPkg  string
	CallerFile string
	CallerFunc string
	CallerLine int
}

// New makes new leveled logger. By default writes to stdout/stderr.
// default format: 2018/01/07 13:02:34 INFO  some message 123
func New(options ...Option) *Logger {

	res := Logger{
		now:         time.Now,
		fatal:       func() { os.Exit(1) },
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		callerDepth: 0,
		mapper:      nopMapper,
		reTrace:     reTraceDefault,
	}
	for _, opt := range options {
		opt(&res)
	}

	if res.format != "" {
		// formatter defined
		var err error
		res.templ, err = template.New("lgr").Parse(res.format)
		if err != nil {
			fmt.Printf("invalid template %s, error %v. switched to %s\n", res.format, err, Short)
			res.format = Short
			res.templ = template.Must(template.New("lgrDefault").Parse(Short))
		}

		buf := bytes.Buffer{}
		if err = res.templ.Execute(&buf, layout{}); err != nil {
			fmt.Printf("failed to execute template %s, error %v. switched to %s\n", res.format, err, Short)
			res.format = Short
			res.templ = template.Must(template.New("lgrDefault").Parse(Short))
		}
	}

	// set *On flags once for optimization on multiple Logf calls
	res.callerOn = strings.Contains(res.format, "{{.Caller") || res.callerFile || res.callerFunc || res.callerPkg
	res.levelBracesOn = strings.Contains(res.format, "[{{.Level}}]") || res.levelBraces

	res.sameStream = isStreamsSame(res.stdout, res.stderr)

	return &res
}

// Logf implements L interface to output with printf style.
// DEBUG and TRACE filtered out by dbg and trace flags.
// ERROR, FATAL and PANIC also send the line to err writer, except with SlogHandler, where only PANIC writes
// its heading and dump there.
// FATAL and PANIC call os.Exit(1), PANIC dumps all goroutine stacks to err first.
func (l *Logger) Logf(format string, args ...any) {
	// to align call depth between (*Logger).Logf() and, for example, Printf()
	l.logf(0, format, args...)
}

// logf writes the message. A non-zero pc is the caller to report, as a slog record carries it,
// otherwise the caller is found on the stack, callerDepth frames above the exported caller of logf.
// nolint gocyclo
func (l *Logger) logf(pc uintptr, format string, args ...any) {

	var lv, msg string
	var found bool
	if len(args) == 0 {
		lv, msg, found = extractLevel(format)
	} else {
		lv, msg, found = extractLevel(fmt.Sprintf(format, args...))
	}

	if l.skips(lv) {
		return
	}

	// hide secrets in the message itself, covers slog handler and panic dump paths
	// as well as the formatted line redacted later in this function.
	// reuse both snapshots so the message and the final line use the same secrets
	own, shared := l.secrets.list(), l.shared.list()
	if len(own)+len(shared) > 0 {
		msg = string(own.hide([]byte(msg), shared))
	}
	if found { // trimmed after hiding, so a secret ending in whitespace still matches
		msg = strings.TrimSpace(msg)
	}

	// if slog handler is set, use it
	if l.slogHandler != nil {
		level := stringToLevel(lv)
		if l.slogHandler.Enabled(context.Background(), level) {
			if pc == 0 {
				// get the caller's PC so slog handlers can resolve source info when AddSource is enabled
				var pcs [1]uintptr
				runtime.Callers(3+l.callerDepth, pcs[:]) // skip runtime.Callers, logf, Logf (+ any extra depth)
				pc = pcs[0]
			}
			record := slog.NewRecord(l.now(), level, msg, pc)
			_ = l.slogHandler.Handle(context.Background(), record)
		}

		// handle FATAL and PANIC levels as they have special behavior, whether the handler took the record or not
		if lv == "FATAL" || lv == "PANIC" {
			if lv == "PANIC" {
				// print panic stack trace
				stack := getDump()
				_, _ = l.stderr.Write([]byte(fmt.Sprintf("\n*** PANIC: %s\n\n%s", msg, stack)))
			}
			l.fatal()
		}
		return
	}

	var ci callerInfo
	if l.callerOn { // optimization to avoid expensive caller evaluation if caller info not in the template
		if pc != 0 {
			ci = l.callerFromPC(pc)
		} else {
			ci = l.reportCaller(l.callerDepth)
		}
	}

	elems := layout{
		DT:         l.now(),
		Level:      l.formatLevel(lv),
		Message:    strings.TrimSuffix(msg, "\n"), // output adds EOL, trim from the message if passed
		CallerFunc: ci.FuncName,
		CallerFile: ci.File,
		CallerPkg:  ci.Pkg,
		CallerLine: ci.Line,
	}

	var data []byte
	if l.format == "" {
		data = []byte(l.formatWithOptions(elems))
	} else {
		buf := bytes.Buffer{}
		err := l.templ.Execute(&buf, elems) // once constructed, a template may be executed safely in parallel.
		if err != nil {
			fmt.Printf("failed to execute template, %v\n", err) // should never happen
		}
		data = buf.Bytes()
	}

	if l.levelBracesOn { // rearrange space in short levels
		data = bytes.Replace(data, []byte("[WARN ]"), []byte("[WARN] "), 1)
		data = bytes.Replace(data, []byte("[INFO ]"), []byte("[INFO] "), 1)
	}
	// hidden with the line end attached, so a secret ending in a newline still matches here,
	// and the line end is put back when a secret took it, so the next line stays separate
	data = own.hide(append(data, '\n'), shared)
	if data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}

	l.lock.Lock()
	_, _ = l.stdout.Write(data)

	// write to err as well for high levels, exit(1) on fatal and panic and dump stack on panic level
	switch lv {
	case "ERROR":
		if !l.sameStream {
			_, _ = l.stderr.Write(data)
		}
		if l.errorDump {
			stackInfo := make([]byte, 1024*1024)
			if stackSize := runtime.Stack(stackInfo, false); stackSize > 0 {
				traceLines := l.reTrace.Split(string(stackInfo[:stackSize]), -1)
				if len(traceLines) > 0 {
					_, _ = l.stdout.Write([]byte(">>> stack trace:\n" + traceLines[len(traceLines)-1]))
				}
			}
		}
	case "FATAL":
		if !l.sameStream {
			_, _ = l.stderr.Write(data)
		}
		l.fatal()
	case "PANIC":
		if !l.sameStream {
			_, _ = l.stderr.Write(data)
		}
		_, _ = l.stderr.Write(getDump())
		l.fatal()
	}

	l.lock.Unlock()
}

// skips reports whether this logger drops messages at level lv, DEBUG without Debug or TRACE without Trace.
func (l *Logger) skips(lv string) bool {
	return (lv == "DEBUG" && !l.dbg) || (lv == "TRACE" && !l.trace)
}

// hideSecrets replaces this logger's secrets and the package-level ones it hides in s.
// A nil logger, as a type embedding *Logger may hold, hides nothing.
func (l *Logger) hideSecrets(s string) string {
	if l == nil {
		return s
	}
	own, shared := l.secrets.list(), l.shared.list()
	if len(own)+len(shared) == 0 {
		return s
	}
	return string(own.hide([]byte(s), shared))
}

// AddSecrets adds values to hide in this logger's output. Safe to call while other goroutines log.
// Empty and whitespace-only values are ignored.
func (l *Logger) AddSecrets(vals ...string) {
	l.secrets.add(vals...)
}

// RemoveSecrets stops hiding values in this logger's output, the ones set by Secret option too.
// Package-level secrets are not affected.
func (l *Logger) RemoveSecrets(vals ...string) {
	l.secrets.remove(vals...)
}

type callerInfo struct {
	File     string
	Line     int
	FuncName string
	Pkg      string
}

// calldepth 0 identifying the caller of reportCaller()
func (l *Logger) reportCaller(calldepth int) (res callerInfo) {

	// caller gets file, line number abd function name via runtime.Callers
	// file looks like /go/src/github.com/go-pkgz/lgr/logger.go
	// file is an empty string if not known.
	// funcName looks like:
	//   main.Test
	//   foo/bar.Test
	//   foo/bar.Test.func1
	//   foo/bar.(*Bar).Test
	//   foo/bar.glob..func1
	// funcName is an empty string if not known.
	// line is a zero if not known.
	caller := func(calldepth int) (file string, line int, funcName string) {
		pcs := make([]uintptr, 1)
		n := runtime.Callers(calldepth, pcs)
		if n != 1 {
			return "", 0, ""
		}

		frame, _ := runtime.CallersFrames(pcs).Next()

		return frame.File, frame.Line, frame.Function
	}

	// add 5 to adjust stack level because it was called from 3 nested functions added by lgr, i.e. caller,
	// reportCaller and logf, plus 2 frames by runtime
	return l.newCallerInfo(caller(calldepth + 2 + 3))
}

// callerFromPC reports the caller at the program counter pc, as slog.Record.PC holds it
func (l *Logger) callerFromPC(pc uintptr) callerInfo {
	frame, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	return l.newCallerInfo(frame.File, frame.Line, frame.Function)
}

// newCallerInfo makes callerInfo from the file path, line and full function name of a stack frame
func (l *Logger) newCallerInfo(filePath string, line int, funcName string) (res callerInfo) {
	if (filePath == "") || (line <= 0) || (funcName == "") {
		return callerInfo{}
	}

	_, pkgInfo := path.Split(path.Dir(filePath))
	res.Pkg = strings.Split(pkgInfo, "@")[0] // remove version from package name

	res.File = filePath
	if pathElems := strings.Split(filePath, "/"); len(pathElems) > 2 {
		res.File = strings.Join(pathElems[len(pathElems)-2:], "/")
	}
	res.Line = line

	funcNameElems := strings.Split(funcName, "/")
	res.FuncName = funcNameElems[len(funcNameElems)-1]

	return res
}

// speed-optimized version of formatter, used with individual options only, i.e. without Format call
func (l *Logger) formatWithOptions(elems layout) (res string) {

	orElse := func(flag bool, fnTrue func() string, fnFalse func() string) string {
		if flag {
			return fnTrue()
		}
		return fnFalse()
	}
	nothing := func() string { return "" }

	parts := make([]string, 0, 4)

	dt := orElse(l.msec,
		func() string { return elems.DT.Format("2006/01/02 15:04:05.000") },
		func() string { return elems.DT.Format("2006/01/02 15:04:05") },
	)
	if l.mapper.TimeFunc != nil {
		dt = l.mapper.TimeFunc(dt)
	}

	parts = append(
		parts,
		dt,
		l.levelMapper(elems.Level)(orElse(l.levelBraces,
			func() string { return `[` + elems.Level + `]` },
			func() string { return elems.Level },
		)),
	)

	if l.callerFile || l.callerFunc || l.callerPkg {
		var callerParts []string
		v := orElse(l.callerFile, func() string { return elems.CallerFile + ":" + strconv.Itoa(elems.CallerLine) }, nothing)
		if v != "" {
			callerParts = append(callerParts, v)
		}
		if v := orElse(l.callerFunc, func() string { return elems.CallerFunc }, nothing); v != "" {
			callerParts = append(callerParts, v)
		}
		if v := orElse(l.callerPkg, func() string { return elems.CallerPkg }, nothing); v != "" {
			callerParts = append(callerParts, v)
		}

		caller := "{" + strings.Join(callerParts, " ") + "}"
		if l.mapper.CallerFunc != nil {
			caller = l.mapper.CallerFunc(caller)
		}
		parts = append(parts, caller)
	}

	msg := elems.Message
	if l.mapper.MessageFunc != nil {
		msg = l.mapper.MessageFunc(elems.Message)
	}

	parts = append(parts, l.levelMapper(elems.Level)(msg))
	return strings.Join(parts, " ")
}

// formatLevel aligns level to 5 chars
func (l *Logger) formatLevel(lv string) string {

	spaces := ""
	if len(lv) == 4 {
		spaces = " "
	}
	return lv + spaces
}

// extractLevel parses a message with an optional level prefix and returns the level and the message without it.
// A bare level counts only when followed by whitespace (space, tab, CR or LF), a colon or the end of the line,
// so "WARNING" is not WARN; a bracketed level may be followed by anything. A line without a recognized prefix is INFO,
// with found false. The message is the rest of the line as it is, separator included; callers decide how to trim it.
func extractLevel(line string) (level, msg string, found bool) {
	for _, lv := range levels {
		if rest, ok := strings.CutPrefix(line, "["+lv+"]"); ok {
			return lv, rest, true
		}
		if rest, ok := strings.CutPrefix(line, lv); ok && (rest == "" || strings.IndexByte(" \t\r\n:", rest[0]) >= 0) {
			return lv, rest, true
		}
	}
	return "INFO", line, false
}

func (l *Logger) levelMapper(level string) mapFunc {

	nop := func(s string) string {
		return s
	}

	switch level {
	case "TRACE", "DEBUG":
		if l.mapper.DebugFunc == nil {
			return nop
		}
		return l.mapper.DebugFunc
	case "INFO ":
		if l.mapper.InfoFunc == nil {
			return nop
		}
		return l.mapper.InfoFunc
	case "WARN ":
		if l.mapper.WarnFunc == nil {
			return nop
		}
		return l.mapper.WarnFunc
	case "ERROR", "PANIC", "FATAL":
		if l.mapper.ErrorFunc == nil {
			return nop
		}
		return l.mapper.ErrorFunc
	}
	return func(s string) string { return s }
}

// getDump reads runtime stack and returns as a string
func getDump() []byte {
	maxSize := 5 * 1024 * 1024
	stacktrace := make([]byte, maxSize)
	length := min(runtime.Stack(stacktrace, true), maxSize)
	return stacktrace[:length]
}

// isStreamsSame checks if two streams are the same by comparing file which they refer to
func isStreamsSame(s1, s2 io.Writer) bool {
	s1File, outOk := s1.(*os.File)
	s2File, errOk := s2.(*os.File)
	if outOk && errOk {
		outStat, err := s1File.Stat()
		if err != nil {
			return false
		}
		errStat, err := s2File.Stat()
		if err != nil {
			return false
		}
		return os.SameFile(outStat, errStat)
	}
	return sameWriter(s1, s2)
}

// sameWriter compares two writers. Comparing two values of the same type that can't be compared, a writer made
// of a func for one, panics, so such writers are treated as distinct streams.
func sameWriter(s1, s2 io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return s1 == s2
}
