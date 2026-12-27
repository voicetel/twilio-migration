// Command twilio-migration copies account configuration from a Twilio account
// to a VoiceML account: phone numbers, TwiML applications, SIP trunking,
// messaging, conversations and more (--coverage prints the full list). It reads
// from Twilio with the official twilio-go SDK and writes to VoiceML with the
// official voiceml-go-sdk.
//
// Credentials are read from the environment (TWILIO_ACCOUNT_SID,
// TWILIO_AUTH_TOKEN, VOICEML_ACCOUNT_SID, VOICEML_AUTH_TOKEN) or prompted for
// interactively. Run with --dry-run first to preview.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/term"

	voiceml "github.com/voicetel/voiceml-go-sdk"

	"github.com/voicetel/twilio-migration/internal/config"
	"github.com/voicetel/twilio-migration/internal/migrate"
	"github.com/voicetel/twilio-migration/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		dryRun  = flag.Bool("dry-run", false, "preview what would be migrated without writing to VoiceML")
		baseURL = flag.String("voiceml-base-url", "", "override the VoiceML API base URL (default https://voiceml.voicetel.com)")
		only    = flag.String("only", "", "comma-separated migrator names to run, in dependency order whatever order they are given in. Default: "+
			strings.Join(names(migrate.Default()), ", ")+". Only when named: "+strings.Join(names(migrate.OptIn()), ", "))
		assumeYes    = flag.Bool("yes", false, "skip the confirmation prompt before writing")
		showVersion  = flag.Bool("version", false, "print the version (matches the VoiceML OpenAPI/SDK version) and exit")
		showCoverage = flag.Bool("coverage", false, "print the resource coverage matrix (what is migrated / unmigratable / planned) and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("twilio-migration %s (targets VoiceML OpenAPI %s; linked voiceml-go-sdk %s)\n",
			version.Version, version.Version, voiceml.Version)
		return nil
	}

	if *showCoverage {
		printCoverage(os.Stdout)
		return nil
	}

	base := config.Config{
		DryRun:         *dryRun,
		VoiceMLBaseURL: *baseURL,
		Only:           splitCSV(*only),
	}

	selected, unknown := migrate.Select(migrate.Default(), migrate.OptIn(), base.Only)
	if len(unknown) > 0 {
		return fmt.Errorf("unknown name(s) in --only: %s (available: %s)", strings.Join(unknown, ", "),
			strings.Join(names(slices.Concat(migrate.Default(), migrate.OptIn())), ", "))
	}

	prompter := newTerminalPrompter()
	cfg, err := config.Load(base, os.Getenv, prompter)
	if err != nil {
		return err
	}

	fmt.Printf("Source (Twilio):      %s\n", cfg.TwilioAccountSid)
	fmt.Printf("Destination (VoiceML): %s @ %s\n", cfg.VoiceMLAccountSid, baseURLOrDefault(cfg.VoiceMLBaseURL))
	fmt.Printf("Resources:            %s\n", strings.Join(names(selected), ", "))
	if cfg.DryRun {
		fmt.Println("Mode:                 DRY RUN (no writes)")
	} else {
		fmt.Println("Mode:                 LIVE (will create resources on VoiceML)")
		if !*assumeYes && !prompter.confirm("Proceed?") {
			return fmt.Errorf("aborted")
		}
	}

	clients, err := migrate.NewClients(cfg)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stderr := os.Stderr
	defer context.AfterFunc(ctx, func() {
		// Give the signals back their default action: a second one quits at once.
		stop()
		_, _ = fmt.Fprintln(stderr, "\ninterrupted: stopping after the current resource (interrupt again to quit now; generated passwords not yet shown would be lost)")
	})()

	return migrateAll(ctx, os.Stdout, clients, selected, migrate.Options{DryRun: cfg.DryRun})
}

// migrateAll runs the migrators, printing each one's outcome as it finishes. It
// returns an error if any item failed or the run was interrupted.
func migrateAll(ctx context.Context, w io.Writer, c *migrate.Clients, ms []migrate.Migrator, opts migrate.Options) error {
	ran, failures := 0, 0
	_, _ = fmt.Fprintln(w, "\nResults:")
	err := migrate.Run(ctx, c, ms, opts, func(r migrate.Result) {
		ran++
		failures += report(w, r)
	})
	if err != nil {
		return fmt.Errorf("run interrupted after %d of %d resource(s), %d item(s) failed: %w", ran, len(ms), failures, err)
	}
	if failures > 0 {
		return fmt.Errorf("%d item(s) failed", failures)
	}
	return nil
}

// nothingToDo reports whether a skipped item's detail only says that the item
// is in place ("already present on VoiceML", "already attached on VoiceML").
// Anything further in the detail is worth showing.
func nothingToDo(detail string) bool {
	return detail == "" || strings.HasPrefix(detail, "already ") && strings.HasSuffix(detail, " on VoiceML")
}

// report prints one resource's summary and returns its failure count.
func report(w io.Writer, r migrate.Result) int {
	failed := r.Count(migrate.StatusFailed)
	_, _ = fmt.Fprintf(w, "  %-24s created=%d skipped=%d planned=%d failed=%d\n",
		r.Resource,
		r.Count(migrate.StatusCreated),
		r.Count(migrate.StatusSkipped),
		r.Count(migrate.StatusPlanned),
		failed,
	)
	for _, it := range r.Items {
		switch {
		case it.Status == migrate.StatusFailed:
			_, _ = fmt.Fprintf(w, "      FAILED %s: %s\n", it.ID, it.Detail)
		case it.Status == migrate.StatusCreated && it.Detail != "":
			// Surfaces generated SIP credential passwords for redistribution.
			_, _ = fmt.Fprintf(w, "      %s: %s\n", it.ID, it.Detail)
		case it.Status == migrate.StatusPlanned && it.Detail == "":
			_, _ = fmt.Fprintf(w, "      planned %s\n", it.ID)
		case it.Status == migrate.StatusPlanned:
			_, _ = fmt.Fprintf(w, "      planned %s: %s\n", it.ID, it.Detail)
		case it.Status == migrate.StatusSkipped && !nothingToDo(it.Detail):
			_, _ = fmt.Fprintf(w, "      skipped %s: %s\n", it.ID, it.Detail)
		}
	}
	return failed
}

// printCoverage prints the resource coverage matrix grouped by status.
func printCoverage(w *os.File) {
	_, _ = fmt.Fprintln(w, "Resource coverage (Twilio → VoiceML):")
	for _, status := range []migrate.Coverage{migrate.CovMigrated, migrate.CovRoadmap, migrate.CovUnmigratable} {
		_, _ = fmt.Fprintf(w, "\n[%s]\n", status)
		for _, e := range migrate.Inventory() {
			if e.Status != status {
				continue
			}
			if text := e.Reason + e.Note; text != "" {
				_, _ = fmt.Fprintf(w, "  %-31s %s\n", e.Resource, text)
			} else {
				_, _ = fmt.Fprintf(w, "  %s\n", e.Resource)
			}
		}
	}
}

func names(ms []migrate.Migrator) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Name())
	}
	return out
}

func baseURLOrDefault(u string) string {
	if strings.TrimSpace(u) == "" {
		return "https://voiceml.voicetel.com"
	}
	return u
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// terminalPrompter reads interactive input from the real terminal. Secrets are
// read without echo when stdin is a TTY. Every prompt must go through the same
// terminalPrompter: its reader buffers ahead, so with piped input a second
// reader would find the remaining answers already consumed.
type terminalPrompter struct {
	r *bufio.Reader
}

func newTerminalPrompter() *terminalPrompter {
	return &terminalPrompter{r: bufio.NewReader(os.Stdin)}
}

func (p *terminalPrompter) Line(label string) (string, error) {
	fmt.Printf("%s: ", label)
	s, err := p.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func (p *terminalPrompter) Secret(label string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		// Not a TTY (piped input): fall back to a plain line read.
		return p.Line(label)
	}
	fmt.Printf("%s: ", label)
	b, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// confirm asks a yes/no question; anything but y or yes, or no input, is a no.
func (p *terminalPrompter) confirm(prompt string) bool {
	fmt.Printf("%s [y/N] ", prompt)
	line, err := p.r.ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
