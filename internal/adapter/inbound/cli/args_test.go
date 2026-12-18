package cli

import (
	"strings"
	"testing"
)

func TestParseArgs_Export(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		argv    []string
		want    Args
		wantErr string
	}{
		{
			name: "stdout",
			argv: []string{"export", "--format", "focus-subset", "--month", "2026-11"},
			want: Args{Mode: "export", ConfigPath: DefaultConfigPath, Month: "2026-11", Format: FormatFOCUSSubset},
		},
		{
			name: "out and config",
			argv: []string{"export", "--format", "focus-subset", "--month", "2026-11", "--out", "nov.csv", "--config", "c.yaml"},
			want: Args{Mode: "export", ConfigPath: "c.yaml", Month: "2026-11", Format: FormatFOCUSSubset, Out: "nov.csv"},
		},
		{name: "missing format", argv: []string{"export", "--month", "2026-11"}, wantErr: "--format focus-subset"},
		{name: "unknown format", argv: []string{"export", "--format", "focus", "--month", "2026-11"}, wantErr: `got "focus"`},
		{name: "missing month", argv: []string{"export", "--format", "focus-subset"}, wantErr: "requires --month"},
		{name: "invalid month", argv: []string{"export", "--format", "focus-subset", "--month", "2026-13"}, wantErr: "invalid --month"},
		{name: "unknown flag", argv: []string{"export", "--format", "focus-subset", "--month", "2026-11", "--oracle", "x"}, wantErr: "parsing export flags"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseArgs(tt.argv)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseArgs(%v) err = %v, want it to contain %q", tt.argv, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseArgs(%v): %v", tt.argv, err)
			}
			if got != tt.want {
				t.Fatalf("ParseArgs(%v) = %+v, want %+v", tt.argv, got, tt.want)
			}
		})
	}
}

func TestUsage_ExportSaysMigrations(t *testing.T) {
	t.Parallel()
	u := Usage()
	if !strings.Contains(u, "azurecostmap export") || !strings.Contains(u, "applies pending graph migrations") {
		t.Fatalf("usage does not describe export and its migrations:\n%s", u)
	}
}

func TestParseArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		argv       []string
		wantMode   string
		wantConfig string
		wantAddr   string
		wantErr    bool
	}{
		{"no args defaults to sync", nil, "sync", DefaultConfigPath, "", false},
		{"sync subcommand", []string{"sync"}, "sync", DefaultConfigPath, "", false},
		{"sync with config", []string{"sync", "--config", "c.yaml"}, "sync", "c.yaml", "", false},
		{"legacy flags default to sync", []string{"--config", "c.yaml"}, "sync", "c.yaml", "", false},
		{"serve defaults to loopback", []string{"serve"}, "serve", DefaultConfigPath, "127.0.0.1:8080", false},
		{"serve with addr", []string{"serve", "--addr", ":9090"}, "serve", DefaultConfigPath, ":9090", false},
		{"unknown subcommand", []string{"frobnicate"}, "", "", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseArgs(tt.argv)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseArgs(%v) err = %v, wantErr %v", tt.argv, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.Mode != tt.wantMode {
				t.Errorf("mode = %q, want %q", got.Mode, tt.wantMode)
			}
			if got.ConfigPath != tt.wantConfig {
				t.Errorf("config = %q, want %q", got.ConfigPath, tt.wantConfig)
			}
			if got.Mode == "serve" && got.Addr != tt.wantAddr {
				t.Errorf("addr = %q, want %q", got.Addr, tt.wantAddr)
			}
		})
	}
}
