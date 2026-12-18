// Package cli is the inbound (driving) adapter that turns command-line arguments
// into calls on the application's inbound port. It owns argument parsing and the
// sync/serve command shells; the composition root (cmd/azurecostmap) builds the
// outbound adapters and hands the wired application in.
package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	// DefaultServerAddr is the serve subcommand's default HTTP listen address:
	// loopback only, so the cost data is not reachable from the network unless
	// --addr asks for it.
	DefaultServerAddr = "127.0.0.1:8080"
	// DefaultConfigPath is the default YAML config path for both subcommands.
	DefaultConfigPath = "./config.yaml"
)

// Args is the resolved CLI shape after subcommand + flag parsing.
type Args struct {
	Mode       string // "sync", "serve", "reconcile", or "export"
	ConfigPath string
	Addr       string // only set when Mode == "serve"
	Month      string // YYYY-MM; optional for sync (enables cost ingest), required for reconcile and export
	OraclePath string // only set when Mode == "reconcile"; path to the .xlsx oracle export
	Format     string // only set when Mode == "export"; FormatFOCUSSubset
	Out        string // only set when Mode == "export"; output file, empty means stdout
}

// FormatFOCUSSubset is the only export format: FOCUS 1.4 column semantics, a
// subset of the columns.
const FormatFOCUSSubset = "focus-subset"

// ParseArgs resolves argv into a mode + flag values:
//
//	azurecostmap sync  [--config path]
//	azurecostmap serve [--config path] [--addr 127.0.0.1:8080]
//	azurecostmap reconcile --month YYYY-MM --oracle path.xlsx [--config path]
//	azurecostmap export --format focus-subset --month YYYY-MM [--out file] [--config path]
//	azurecostmap       [--config path]        (legacy → treated as `sync`)
func ParseArgs(argv []string) (Args, error) {
	mode, rest := splitSubcommand(argv)
	switch mode {
	case "sync":
		fs := flag.NewFlagSet("sync", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfgPath := fs.String("config", DefaultConfigPath, "path to YAML config file")
		month := fs.String("month", "", "billing month YYYY-MM; when set, ingest + reconcile that month's cost")
		if err := fs.Parse(rest); err != nil {
			return Args{}, fmt.Errorf("parsing sync flags: %w", err)
		}
		if *month != "" {
			if _, err := time.Parse("2006-01", *month); err != nil {
				return Args{}, fmt.Errorf("invalid --month %q (want YYYY-MM): %w", *month, err)
			}
		}
		return Args{Mode: "sync", ConfigPath: *cfgPath, Month: *month}, nil
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfgPath := fs.String("config", DefaultConfigPath, "path to YAML config file")
		addr := fs.String("addr", DefaultServerAddr, "HTTP listen address")
		if err := fs.Parse(rest); err != nil {
			return Args{}, fmt.Errorf("parsing serve flags: %w", err)
		}
		return Args{Mode: "serve", ConfigPath: *cfgPath, Addr: *addr}, nil
	case "reconcile":
		fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfgPath := fs.String("config", DefaultConfigPath, "path to YAML config file")
		month := fs.String("month", "", "billing month YYYY-MM to reconcile (required)")
		oracle := fs.String("oracle", "", "path to the .xlsx cost oracle export (required)")
		if err := fs.Parse(rest); err != nil {
			return Args{}, fmt.Errorf("parsing reconcile flags: %w", err)
		}
		if *month == "" {
			return Args{}, fmt.Errorf("reconcile requires --month YYYY-MM")
		}
		if _, err := time.Parse("2006-01", *month); err != nil {
			return Args{}, fmt.Errorf("invalid --month %q (want YYYY-MM): %w", *month, err)
		}
		if *oracle == "" {
			return Args{}, fmt.Errorf("reconcile requires --oracle <path to .xlsx>")
		}
		return Args{Mode: "reconcile", ConfigPath: *cfgPath, Month: *month, OraclePath: *oracle}, nil
	case "export":
		fs := flag.NewFlagSet("export", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfgPath := fs.String("config", DefaultConfigPath, "path to YAML config file")
		format := fs.String("format", "", "export format (required): "+FormatFOCUSSubset)
		month := fs.String("month", "", "complete billing month YYYY-MM to export (required)")
		out := fs.String("out", "", "output file, replaced atomically; stdout when omitted")
		if err := fs.Parse(rest); err != nil {
			return Args{}, fmt.Errorf("parsing export flags: %w", err)
		}
		if *format != FormatFOCUSSubset {
			return Args{}, fmt.Errorf("export requires --format %s (got %q)", FormatFOCUSSubset, *format)
		}
		if *month == "" {
			return Args{}, fmt.Errorf("export requires --month YYYY-MM")
		}
		if _, err := time.Parse("2006-01", *month); err != nil {
			return Args{}, fmt.Errorf("invalid --month %q (want YYYY-MM): %w", *month, err)
		}
		return Args{Mode: "export", ConfigPath: *cfgPath, Month: *month, Format: *format, Out: *out}, nil
	default:
		return Args{}, fmt.Errorf("unknown subcommand %q", mode)
	}
}

// splitSubcommand picks the subcommand from argv and returns the remainder. An
// empty argv or a leading flag defaults to "sync" so legacy invocations work.
func splitSubcommand(argv []string) (mode string, rest []string) {
	if len(argv) == 0 {
		return "sync", nil
	}
	first := argv[0]
	if strings.HasPrefix(first, "-") {
		return "sync", argv
	}
	return first, argv[1:]
}

// Usage returns the CLI usage text.
func Usage() string {
	return strings.Join([]string{
		"usage:",
		"  azurecostmap sync      [--config path] [--month YYYY-MM]",
		"  azurecostmap serve     [--config path] [--addr 127.0.0.1:8080]   (use --addr :8080 to listen on all interfaces)",
		"  azurecostmap reconcile  --month YYYY-MM --oracle path.xlsx [--config path]",
		"  azurecostmap export     --format focus-subset --month YYYY-MM [--out file] [--config path]",
		"                      (complete months only; stdout without --out; applies pending graph migrations on start)",
		"  azurecostmap           [--config path]        (legacy — equivalent to `sync`)",
	}, "\n")
}
