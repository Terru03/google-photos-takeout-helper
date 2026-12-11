package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/blocksize"
	"github.com/Terru03/google-photos-takeout-helper/tools/internal/rescueid"
)

var errDeferZip = errors.New("defer ZIP")

type rescueState struct {
	Version       int               `json:"version"`
	Source        string            `json:"source"`
	SourceSize    int64             `json:"source_size"`
	SourceModTime int64             `json:"source_mod_time"`
	Target        string            `json:"target"`
	SourceID      string            `json:"source_id"`
	TargetID      string            `json:"target_id"`
	LogID         string            `json:"log_id,omitempty"`
	Phase         string            `json:"phase"`
	FinalBad      []json.RawMessage `json:"final_bad_ranges"`
}

type manifestEntry struct {
	ZipPath     string           `json:"zipPath"`
	ZipSize     int64            `json:"zipSize"`
	ZipModified time.Time        `json:"zipModified"`
	Status      string           `json:"status"`
	Error       string           `json:"error,omitempty"`
	Summary     *manifestSummary `json:"summary,omitempty"`
}

type manifestSummary struct {
	TotalMedia                   int `json:"totalMedia"`
	OutputMedia                  int `json:"outputMedia"`
	Errors                       int `json:"errors"`
	MetadataVerificationFailures int `json:"metadataVerificationFailures"`
}

type config struct {
	sourceDir   string
	recoveryDir string
	outputDir   string
	workDir     string
	stagingDir  string
	rescueTool  string
	cliTool     string
	motionTool  string
	startAt     int
	stopAfter   int
	stallLimit  time.Duration
	zipLimit    time.Duration
	stopGrace   time.Duration
	readTimeout time.Duration
	motionLimit time.Duration
	// Optional rescue-file block sizes; empty means use its defaults.
	coarseBlock  string
	reverseBlock string
}

type zipJob struct {
	Index     int    `json:"index"`
	Total     int    `json:"total"`
	Source    string `json:"source"`
	Attempt   int    `json:"attempt"`
	LastError string `json:"lastError,omitempty"`
}

type queueResult struct {
	Processed int
	Deferred  []zipJob
}

type deferredReport struct {
	CreatedAt time.Time `json:"createdAt"`
	Processed int       `json:"processed"`
	Deferred  []zipJob  `json:"deferred"`
}

type watchOptions struct {
	StallTimeout time.Duration
	MaxRuntime   time.Duration
	StopGrace    time.Duration
	PollInterval time.Duration
}

type watchdogError struct {
	Reason      string
	Limit       time.Duration
	KillError   error
	ProcessExit bool
}

func (err *watchdogError) Error() string {
	message := fmt.Sprintf("command watchdog: %s after %s", err.Reason, err.Limit)
	if err.KillError != nil {
		message += ": kill: " + err.KillError.Error()
	}
	if !err.ProcessExit {
		message += ": child did not exit"
	}
	return message
}

type progressTracker struct {
	mu         sync.Mutex
	marker     string
	lastChange time.Time
}

func main() {
	var cfg config
	flag.StringVar(&cfg.sourceDir, "source-dir", "", "folder with original Takeout ZIPs")
	flag.StringVar(&cfg.recoveryDir, "recovery-dir", "", "folder for one recovered ZIP")
	flag.StringVar(&cfg.outputDir, "output", "", "final photo output")
	flag.StringVar(&cfg.workDir, "work", "", "ZIP extract work folder")
	flag.StringVar(&cfg.stagingDir, "staging-output", "", "staging output folder")
	flag.StringVar(&cfg.rescueTool, "rescue-tool", "", "rescue-file executable")
	flag.StringVar(&cfg.cliTool, "gtf-cli", "", "gtf-cli executable")
	flag.StringVar(&cfg.motionTool, "motionphoto2", "", "MotionPhoto2 executable")
	flag.IntVar(&cfg.startAt, "start", 1, "first sorted ZIP number")
	flag.IntVar(&cfg.stopAfter, "stop-after", 0, "stop after this many ZIPs; zero means all")
	flag.DurationVar(&cfg.stallLimit, "rescue-stall-limit", 5*time.Minute, "defer ZIP after no rescue progress")
	flag.DurationVar(&cfg.zipLimit, "rescue-zip-limit", 45*time.Minute, "defer ZIP after total rescue time")
	flag.DurationVar(&cfg.stopGrace, "rescue-stop-grace", 2*time.Minute, "time allowed for a stopped rescue process to exit")
	flag.DurationVar(&cfg.readTimeout, "rescue-read-timeout", 90*time.Second, "timeout passed to one rescue read")
	flag.StringVar(&cfg.coarseBlock, "rescue-coarse-block", "", "rescue-file -coarse-block, 64K to 1G (default: rescue-file default, 64M)")
	flag.StringVar(&cfg.reverseBlock, "rescue-reverse-block", "", "rescue-file -reverse-block, 64K to 1G (default: same as coarse block)")
	flag.DurationVar(&cfg.motionLimit, "motion-pair-timeout", 2*time.Minute, "maximum time for one MotionPhoto2 pair")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config) error {
	var err error
	cfg.sourceDir, err = cleanRequiredDir(cfg.sourceDir, "source-dir")
	if err != nil {
		return err
	}
	cfg.recoveryDir, err = cleanRequiredDir(cfg.recoveryDir, "recovery-dir")
	if err != nil {
		return err
	}
	cfg.outputDir, err = cleanRequiredDir(cfg.outputDir, "output")
	if err != nil {
		return err
	}
	cfg.workDir, err = cleanRequiredDir(cfg.workDir, "work")
	if err != nil {
		return err
	}
	cfg.stagingDir, err = cleanRequiredDir(cfg.stagingDir, "staging-output")
	if err != nil {
		return err
	}
	for name, path := range map[string]*string{
		"rescue-tool":  &cfg.rescueTool,
		"gtf-cli":      &cfg.cliTool,
		"motionphoto2": &cfg.motionTool,
	} {
		*path, err = cleanRequiredFile(*path, name)
		if err != nil {
			return err
		}
	}
	if cfg.startAt < 1 {
		return errors.New("start must be at least 1")
	}
	if cfg.stallLimit <= 0 {
		return errors.New("rescue-stall-limit must be positive")
	}
	if cfg.zipLimit <= 0 {
		return errors.New("rescue-zip-limit must be positive")
	}
	if cfg.stopGrace <= 0 {
		return errors.New("rescue-stop-grace must be positive")
	}
	if cfg.readTimeout <= 0 {
		return errors.New("rescue-read-timeout must be positive")
	}
	if err := validateBlockFlags(&cfg); err != nil {
		return err
	}
	if cfg.motionLimit <= 0 {
		return errors.New("motion-pair-timeout must be positive")
	}

	sources, err := findSourceZips(cfg.sourceDir)
	if err != nil {
		return err
	}
	if cfg.startAt > len(sources) {
		return fmt.Errorf("start %d exceeds ZIP count %d", cfg.startAt, len(sources))
	}

	archiveDir := filepath.Join(cfg.outputDir, ".gtf", "recovery")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return err
	}
	logPath, reportPath := runnerOutputPaths(archiveDir, time.Now())
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	out := io.MultiWriter(os.Stdout, logFile)

	jobs := make([]zipJob, 0, len(sources)-cfg.startAt+1)
	var postponed []zipJob
	for index := cfg.startAt - 1; index < len(sources); index++ {
		job := zipJob{
			Index:   index + 1,
			Total:   len(sources),
			Source:  sources[index],
			Attempt: 1,
		}
		target := filepath.Join(
			cfg.recoveryDir,
			strings.TrimSuffix(filepath.Base(job.Source), filepath.Ext(job.Source))+".recovered.zip",
		)
		if state, stateErr := loadRescueState(target + ".rescue-state.json"); stateErr == nil && state.Phase == "reverse" {
			job.Attempt = 2
			job.LastError = "saved reverse rescue state"
			postponed = append(postponed, job)
			fmt.Fprintf(
				out,
				"POSTPONE %d/%d %s saved_phase=reverse\n",
				job.Index,
				job.Total,
				filepath.Base(job.Source),
			)
			continue
		}
		jobs = append(jobs, job)
	}
	jobs = append(jobs, postponed...)
	result, err := runDeferredQueue(
		ctx,
		out,
		jobs,
		cfg.stopAfter,
		func(ctx context.Context, job zipJob) error {
			return processZip(ctx, cfg, archiveDir, out, job)
		},
	)
	if err != nil {
		return err
	}
	if cfg.stopAfter == 0 && len(result.Deferred) == 0 {
		fmt.Fprintln(out, "MOTION FINAL START after all ZIP files")
		if err := runCommand(ctx, out, cfg.cliTool, buildMotionMergeArgs(cfg)...); err != nil {
			return fmt.Errorf("final motion merge: %w", err)
		}
		fmt.Fprintln(out, "MOTION FINAL DONE")
	}
	report := deferredReport{
		CreatedAt: time.Now().UTC(),
		Processed: result.Processed,
		Deferred:  result.Deferred,
	}
	if err := writeJSONFile(reportPath, report); err != nil {
		return err
	}
	fmt.Fprintf(
		out,
		"QUEUE DONE processed=%d deferred=%d report=%s log=%s\n",
		result.Processed,
		len(result.Deferred),
		reportPath,
		logPath,
	)
	return nil
}

func processZip(ctx context.Context, cfg config, archiveDir string, out io.Writer, job zipJob) error {
	source := job.Source
	target := filepath.Join(
		cfg.recoveryDir,
		strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))+".recovered.zip",
	)
	if err := requireChildPath(cfg.recoveryDir, target); err != nil {
		return err
	}

	archiveState := filepath.Join(archiveDir, filepath.Base(target)+".rescue-state.json")
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) && fileExists(archiveState) {
		archived, readErr := loadRescueState(archiveState)
		if readErr != nil || !archived.matchesSource(source, target) || !manifestSuccessful(cfg.outputDir, target, nil) {
			return fmt.Errorf("%w: archived state and manifest do not confirm %s", errDeferZip, filepath.Base(source))
		}
		fmt.Fprintf(out, "SKIP done %d/%d %s\n", job.Index, job.Total, filepath.Base(source))
		return nil
	}
	if err := requireEmptyDir(cfg.workDir); err != nil {
		return err
	}
	if err := requireEmptyDir(cfg.stagingDir); err != nil {
		return err
	}

	fmt.Fprintf(
		out,
		"START %d/%d attempt=%d %s\n",
		job.Index,
		job.Total,
		job.Attempt,
		filepath.Base(source),
	)
	statePath := target + ".rescue-state.json"
	state, stateErr := loadRescueState(statePath)
	switch {
	case stateErr == nil && state.Phase == "done" && fileExists(target):
		// Reopen completed rescues through the same source, target and state
		// validation as incomplete ones before passing them to the ZIP processor.
		if err := runRescueCommand(ctx, cfg, out, job, source, target, state.Phase, false); err != nil {
			return classifyRescueError(source, err)
		}
		fmt.Fprintf(out, "RESCUE already done bad_ranges=%d\n", len(state.FinalBad))
	case errors.Is(stateErr, os.ErrNotExist) && !fileExists(target):
		if err := runRescueCommand(ctx, cfg, out, job, source, target, "", false); err != nil {
			return classifyRescueError(source, err)
		}
	case stateErr == nil && fileExists(target):
		reverse := job.Attempt > 1 && state.Phase == "coarse"
		if err := runRescueCommand(ctx, cfg, out, job, source, target, state.Phase, reverse); err != nil {
			return classifyRescueError(source, err)
		}
	case stateErr != nil && !errors.Is(stateErr, os.ErrNotExist):
		return fmt.Errorf("%w: read rescue state for %s: %v", errDeferZip, filepath.Base(source), stateErr)
	default:
		return fmt.Errorf("%w: target/state mismatch for %s", errDeferZip, filepath.Base(source))
	}

	state, err := loadRescueState(statePath)
	if err != nil {
		return fmt.Errorf("%w: load final rescue state for %s: %v", errDeferZip, filepath.Base(source), err)
	}
	if state.Phase != "done" {
		return fmt.Errorf(
			"%w: rescue incomplete for %s: phase=%s",
			errDeferZip,
			filepath.Base(source),
			state.Phase,
		)
	}
	if len(state.FinalBad) != 0 {
		fmt.Fprintf(
			out,
			"RESCUE review %s bad_ranges=%d; try salvage process\n",
			filepath.Base(source),
			len(state.FinalBad),
		)
	}

	if state.Version != 2 || state.TargetID == "" || !state.matchesSource(source, target) {
		return fmt.Errorf("%w: expected a matching version 2 checkpoint, check the rescue tool version", errDeferZip)
	}
	files := []recoveryFile{
		{path: target, id: state.TargetID},
		{path: statePath},
		{path: target + ".rescue.log", id: state.LogID},
	}
	for i := range files {
		if err := files[i].check(); err != nil {
			return fmt.Errorf("%w: %v", errDeferZip, err)
		}
	}
	if files[0].info.Size() != state.SourceSize {
		return fmt.Errorf("%w: recovered size changed for %s", errDeferZip, filepath.Base(target))
	}
	fmt.Fprintf(out, "PROCESS %d/%d %s\n", job.Index, job.Total, filepath.Base(target))
	if err := runZipProcessor(ctx, cfg, out, target); err != nil {
		return err
	}
	if !manifestSuccessful(cfg.outputDir, target, files[0].info) {
		return fmt.Errorf("%w: manifest does not confirm this version of %s", errDeferZip, filepath.Base(target))
	}
	if err := archiveAndClean(cfg.recoveryDir, archiveDir, source, state, files); err != nil {
		return err
	}

	fmt.Fprintf(out, "DONE %d/%d %s\n", job.Index, job.Total, filepath.Base(source))
	return nil
}

func archiveAndClean(recoveryDir, archiveDir, source string, state rescueState, files []recoveryFile) error {
	target := files[0].path
	if !state.matchesSource(source, target) {
		return fmt.Errorf("%w: source changed or disappeared during processing: %s", errDeferZip, source)
	}
	// Check both destinations before publishing either. A concurrent claim
	// is still rejected atomically by the final publication step.
	destinations := make([]string, len(files))
	for i := range files {
		if err := files[i].check(); err != nil {
			return err
		}
		if i > 0 {
			destinations[i] = filepath.Join(archiveDir, filepath.Base(files[i].path))
			if _, err := os.Lstat(destinations[i]); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("cannot archive to occupied or inaccessible path %s", destinations[i])
			}
		}
	}
	// The state is used to skip processed ZIPs. Publish it after the log.
	for i := len(files) - 1; i > 0; i-- {
		if err := copyFile(files[i].path, destinations[i]); err != nil {
			return err
		}
	}
	// Archiving a large rescue log can take time. Keep the recovered ZIP
	// if the source disappeared or changed while its metadata was copied.
	if !state.matchesSource(source, target) {
		return fmt.Errorf("%w: source changed or disappeared during archival: %s", errDeferZip, source)
	}
	// A changed log or checkpoint must stop cleanup before the ZIP is removed.
	for i := range files {
		if err := files[i].check(); err != nil {
			return err
		}
	}
	for i := range files {
		if err := files[i].check(); err != nil {
			return err
		}
		path := files[i].path
		if err := requireChildPath(recoveryDir, path); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func buildZipProcessArgs(cfg config, target string) []string {
	return []string{
		"--one-zip", target,
		"--work", cfg.workDir,
		"--staging-output", cfg.stagingDir,
		"--output", cfg.outputDir,
		"--timeline-only",
		"--metadata-mode", "file",
		"--verify",
		"--conflict-policy", "merge",
	}
}

func buildMotionMergeArgs(cfg config) []string {
	return []string{
		"--merge-motion-pass",
		"--library", cfg.outputDir,
		"--motionphoto2", cfg.motionTool,
		"--motion-merge-timeout", cfg.motionLimit.String(),
	}
}

func runDeferredQueue(
	ctx context.Context,
	out io.Writer,
	jobs []zipJob,
	stopAfter int,
	execute func(context.Context, zipJob) error,
) (queueResult, error) {
	var result queueResult
	var retry []zipJob
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if stopAfter > 0 && result.Processed >= stopAfter {
			break
		}
		if job.Attempt < 1 {
			job.Attempt = 1
		}
		err := execute(ctx, job)
		switch {
		case err == nil:
			result.Processed++
		case errors.Is(err, errDeferZip):
			if job.Attempt >= 2 {
				job.LastError = err.Error()
				result.Deferred = append(result.Deferred, job)
				fmt.Fprintf(
					out,
					"FINAL DEFER %d/%d %s reason=%q\n",
					job.Index,
					job.Total,
					filepath.Base(job.Source),
					err,
				)
				continue
			}
			job.Attempt = 2
			job.LastError = err.Error()
			retry = append(retry, job)
			fmt.Fprintf(
				out,
				"DEFER %d/%d %s reason=%q\n",
				job.Index,
				job.Total,
				filepath.Base(job.Source),
				err,
			)
		default:
			return result, err
		}
	}

	for i, job := range retry {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if stopAfter > 0 && result.Processed >= stopAfter {
			result.Deferred = append(result.Deferred, retry[i:]...)
			break
		}
		err := execute(ctx, job)
		switch {
		case err == nil:
			result.Processed++
		case errors.Is(err, errDeferZip):
			job.LastError = err.Error()
			result.Deferred = append(result.Deferred, job)
			fmt.Fprintf(
				out,
				"FINAL DEFER %d/%d %s reason=%q\n",
				job.Index,
				job.Total,
				filepath.Base(job.Source),
				err,
			)
		default:
			return result, err
		}
	}
	return result, nil
}

// buildRescueArgs builds the rescue-file command line. Block sizes are forwarded
// only when set, so rescue-file keeps its own default otherwise.
func buildRescueArgs(cfg config, source string, target string, reverse bool) []string {
	args := []string{
		"--source", source,
		"--target", target,
		"--read-timeout", cfg.readTimeout.String(),
	}
	if cfg.coarseBlock != "" {
		args = append(args, "--coarse-block", cfg.coarseBlock)
	}
	if cfg.reverseBlock != "" {
		args = append(args, "--reverse-block", cfg.reverseBlock)
	}
	if reverse {
		args = append(args, "--reverse")
	}
	return args
}

func blockLabel(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// validateBlockFlags checks block sizes once at startup, so a typo stops the
// runner immediately instead of failing and deferring every ZIP in the queue.
func validateBlockFlags(cfg *config) error {
	for _, block := range []struct {
		name  string
		value *string
	}{
		{"rescue-coarse-block", &cfg.coarseBlock},
		{"rescue-reverse-block", &cfg.reverseBlock},
	} {
		*block.value = strings.TrimSpace(*block.value)
		if *block.value == "" {
			continue
		}
		if _, err := blocksize.Parse(*block.value); err != nil {
			return fmt.Errorf("%s: %w", block.name, err)
		}
	}
	return nil
}

func runRescueCommand(
	ctx context.Context,
	cfg config,
	out io.Writer,
	job zipJob,
	source string,
	target string,
	statePhase string,
	reverse bool,
) error {
	mode := "forward"
	if statePhase != "" {
		mode = "resume-" + statePhase
	}
	args := buildRescueArgs(cfg, source, target, reverse)
	if reverse {
		mode = "reverse"
	}
	fmt.Fprintf(
		out,
		"RESCUE attempt=%d mode=%s stall_limit=%s zip_limit=%s read_timeout=%s coarse_block=%s reverse_block=%s\n",
		job.Attempt,
		mode,
		cfg.stallLimit,
		cfg.zipLimit,
		cfg.readTimeout,
		blockLabel(cfg.coarseBlock, blocksize.Default),
		blockLabel(cfg.reverseBlock, blockLabel(cfg.coarseBlock, blocksize.Default)),
	)
	fmt.Fprintf(out, "RUN %s %s\n", cfg.rescueTool, strings.Join(args, " "))
	command := exec.Command(cfg.rescueTool, args...)
	return runCommandWatched(
		ctx,
		out,
		command,
		watchOptions{
			StallTimeout: cfg.stallLimit,
			MaxRuntime:   cfg.zipLimit,
			StopGrace:    cfg.stopGrace,
			PollInterval: time.Second,
		},
	)
}

func classifyRescueError(source string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var watchErr *watchdogError
	if errors.As(err, &watchErr) && !watchErr.ProcessExit {
		return fmt.Errorf(
			"rescue process did not stop for %s; queue halted to prevent duplicate disk reads: %w",
			filepath.Base(source),
			err,
		)
	}
	return fmt.Errorf("%w: rescue %s: %v", errDeferZip, filepath.Base(source), err)
}

func runCommandWatched(
	ctx context.Context,
	out io.Writer,
	command *exec.Cmd,
	options watchOptions,
) error {
	if options.StallTimeout <= 0 || options.MaxRuntime <= 0 || options.StopGrace <= 0 {
		return errors.New("watch limits must be positive")
	}
	if options.PollInterval <= 0 {
		options.PollInterval = time.Second
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}

	started := time.Now()
	tracker := &progressTracker{lastChange: started}
	var outputMu sync.Mutex
	var pumps sync.WaitGroup
	pumps.Add(2)
	go pumpCommandOutput(stdout, out, &outputMu, tracker, &pumps)
	go pumpCommandOutput(stderr, out, &outputMu, tracker, &pumps)

	wait := make(chan error, 1)
	go func() {
		waitErr := command.Wait()
		pumps.Wait()
		wait <- waitErr
	}()

	ticker := time.NewTicker(options.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case waitErr := <-wait:
			return waitErr
		case <-ctx.Done():
			stopErr := stopWatchedCommand(command, wait, "context_cancel", 0, options.StopGrace)
			if !stopErr.ProcessExit {
				return stopErr
			}
			return ctx.Err()
		case now := <-ticker.C:
			if now.Sub(started) >= options.MaxRuntime {
				return stopWatchedCommand(command, wait, "runtime_limit", options.MaxRuntime, options.StopGrace)
			}
			if now.Sub(tracker.lastMoved()) >= options.StallTimeout {
				return stopWatchedCommand(command, wait, "no_progress", options.StallTimeout, options.StopGrace)
			}
		}
	}
}

func stopWatchedCommand(
	command *exec.Cmd,
	wait <-chan error,
	reason string,
	limit time.Duration,
	grace time.Duration,
) *watchdogError {
	killErr := command.Process.Kill()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-wait:
		return &watchdogError{
			Reason:      reason,
			Limit:       limit,
			KillError:   killErr,
			ProcessExit: true,
		}
	case <-timer.C:
		return &watchdogError{
			Reason:      reason,
			Limit:       limit,
			KillError:   killErr,
			ProcessExit: false,
		}
	}
}

func pumpCommandOutput(
	input io.Reader,
	out io.Writer,
	outputMu *sync.Mutex,
	tracker *progressTracker,
	done *sync.WaitGroup,
) {
	defer done.Done()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		tracker.observe(line, time.Now())
		outputMu.Lock()
		fmt.Fprintln(out, line)
		outputMu.Unlock()
	}
	if err := scanner.Err(); err != nil {
		outputMu.Lock()
		fmt.Fprintln(out, "OUTPUT ERROR:", err)
		outputMu.Unlock()
	}
}

func (tracker *progressTracker) observe(line string, now time.Time) {
	marker, ok := rescueProgressMarker(line)
	if !ok {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if marker != tracker.marker {
		tracker.marker = marker
		tracker.lastChange = now
	}
}

func (tracker *progressTracker) lastMoved() time.Time {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	return tracker.lastChange
}

func rescueProgressMarker(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "PROGRESS ") {
		return "", false
	}
	phase := ""
	position := ""
	badBytes := ""
	for _, field := range strings.Fields(line) {
		switch {
		case strings.HasPrefix(field, "phase="):
			phase = field
		case strings.HasPrefix(field, "pos="):
			position = field
		case strings.HasPrefix(field, "bad_candidate_bytes="):
			badBytes = field
		}
	}
	if phase == "" || position == "" {
		return "", false
	}
	return strings.Join([]string{phase, position, badBytes}, "|"), true
}

func findSourceZips(sourceDir string) ([]string, error) {
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if strings.HasPrefix(name, "takeout-") && strings.HasSuffix(name, ".zip") {
			paths = append(paths, filepath.Join(sourceDir, entry.Name()))
		}
	}
	sort.Slice(paths, func(i int, j int) bool {
		return strings.ToLower(filepath.Base(paths[i])) < strings.ToLower(filepath.Base(paths[j]))
	})
	if len(paths) == 0 {
		return nil, errors.New("no Takeout ZIPs found")
	}
	return paths, nil
}

func cleanRequiredDir(path string, name string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder: %s", name, abs)
	}
	return filepath.Clean(abs), nil
}

func cleanRequiredFile(path string, name string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file: %s", name, abs)
	}
	return filepath.Clean(abs), nil
}

func requireChildPath(root string, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("unsafe path outside recovery folder: %s", path)
	}
	return nil
}

func requireEmptyDir(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("folder must be empty before next ZIP: %s", path)
	}
	return nil
}

func loadRescueState(path string) (rescueState, error) {
	var state rescueState
	data, err := os.ReadFile(path)
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal(data, &state)
}

func runCommand(ctx context.Context, out io.Writer, name string, args ...string) error {
	fmt.Fprintf(out, "RUN %s %s\n", name, strings.Join(args, " "))
	command := exec.CommandContext(ctx, name, args...)
	command.Stdout = out
	command.Stderr = out
	if err := command.Run(); err != nil {
		return err
	}
	return nil
}

func manifestSuccessful(outputDir, zipPath string, target os.FileInfo) bool {
	path := filepath.Join(outputDir, ".gtf", "batch", "manifest.jsonl")
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var latest manifestEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var entry manifestEntry
		// An unreadable update could supersede an earlier success. Never use
		// a partial manifest as permission to remove the recovered archive.
		if json.Unmarshal(scanner.Bytes(), &entry) != nil ||
			strings.TrimSpace(entry.ZipPath) == "" || strings.TrimSpace(entry.Status) == "" {
			return false
		}
		if samePath(entry.ZipPath, zipPath) {
			latest = entry
		}
	}
	if scanner.Err() != nil || (latest.Status != "completed" && latest.Status != "completed_with_review") {
		return false
	}
	// Older archived jobs can lack summaries. Never remove a live rescue
	// without evidence for every input, including partially reused previews.
	if latest.Error != "" || (target != nil && latest.Summary == nil) {
		return false
	}
	if s := latest.Summary; s != nil && (s.Errors != 0 || s.MetadataVerificationFailures != 0 ||
		s.TotalMedia <= 0 || s.OutputMedia != s.TotalMedia) {
		return false
	}
	// An archived target no longer exists. For live cleanup, match the same
	// path, size and modification time used by the batch ZIP fingerprint.
	return target == nil || (latest.ZipSize == target.Size() && latest.ZipModified.Equal(target.ModTime()))
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}

func (state rescueState) matchesSource(source, target string) bool {
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() || state.Phase != "done" ||
		!samePath(state.Source, source) || !samePath(state.Target, target) ||
		state.SourceSize != info.Size() || state.SourceModTime != info.ModTime().UnixNano() {
		return false
	}
	if state.Version == 1 {
		// Archived v1 rescues predate file IDs.
		return state.SourceID == "" && state.TargetID == "" && state.LogID == ""
	}
	if state.Version != 2 || state.SourceID == "" {
		return false
	}
	f, err := os.Open(source)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !sameVersion(info, opened) {
		return false
	}
	id, err := rescueid.ID(f)
	return err == nil && id == state.SourceID
}

type recoveryFile struct {
	path string
	id   string
	info os.FileInfo
}

// Bind the first snapshot to the checkpoint ID and check it again before
// archiving or removing any recovery file. Older v2 logs have no saved ID.
func (file *recoveryFile) check() error {
	current, err := os.Lstat(file.path)
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() {
		return fmt.Errorf("unsafe recovery file: %s", file.path)
	}
	f, err := os.Open(file.path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !sameVersion(current, info) {
		return fmt.Errorf("unsafe recovery file: %s", file.path)
	}
	if file.id != "" {
		id, err := rescueid.ID(f)
		if err != nil {
			return err
		}
		if id != file.id {
			return fmt.Errorf("recovery file identity changed: %s", file.path)
		}
	}
	if file.info == nil {
		file.info = info
	} else if !sameVersion(file.info, info) {
		return fmt.Errorf("recovery file changed: %s", file.path)
	}
	return nil
}

func sameVersion(before, after os.FileInfo) bool {
	return after.Mode().IsRegular() && os.SameFile(before, after) &&
		after.Size() == before.Size() && after.ModTime().Equal(before.ModTime())
}

func copyFile(source string, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe archive source %s", source)
	}
	return publishNewFile(target, func(output *os.File) error {
		n, err := io.Copy(output, input)
		if err != nil {
			return err
		}
		current, err := os.Lstat(source)
		if err != nil || n != info.Size() || !sameVersion(info, current) {
			return fmt.Errorf("recovery file changed while archiving %s", source)
		}
		return nil
	})
}

func writeJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return publishNewFile(path, func(output *os.File) error {
		_, err := output.Write(append(data, '\n'))
		return err
	})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
