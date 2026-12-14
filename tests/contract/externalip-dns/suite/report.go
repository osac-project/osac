package suite

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/osac-project/osac/tests/contract/externalip-dns/poll"
)

// externalDNSModule is the pinned publisher module this fixture evaluates.
const externalDNSModule = "sigs.k8s.io/external-dns"

// Report is the contract run's recorded evidence: the lifecycle outcome,
// every checkpoint's polling diagnostics, and the evaluated publisher and
// authority configuration. It is the actionable summary AC-3 requires.
type Report struct {
	WithdrawalFirst string
	Checkpoints     []CheckpointReport
	Prefix          string
	TXTEncryption   string
	BINDVersion     string
	ResolvedSource  string
	ImageDigest     string
}

// CheckpointReport is one released state's polling evidence.
type CheckpointReport struct {
	Label   string
	Absent  bool
	Passes  int
	Elapsed time.Duration
	Detail  string
	Err     error
}

// NewReport captures the evaluated configuration: the registry prefix
// with TXT encryption disabled, the named binary's version, the resolved
// external-dns source from the module graph, and the digest caveat —
// source selection alone cannot establish image provenance.
func NewReport(prefix string) *Report {
	return &Report{
		Prefix:         prefix,
		TXTEncryption:  "disabled",
		BINDVersion:    bindVersion(),
		ResolvedSource: resolvedSource(),
		ImageDigest:    "unverified (not evaluated by this local fixture)",
	}
}

// AddCheckpoint records one checkpoint's polling diagnostics.
func (r *Report) AddCheckpoint(label string, absent bool, diag poll.Diagnostics) {
	r.Checkpoints = append(r.Checkpoints, CheckpointReport{
		Label:   label,
		Absent:  absent,
		Passes:  diag.Passes,
		Elapsed: diag.Elapsed,
		Detail:  diag.Detail,
		Err:     diag.Err,
	})
}

func (r *Report) String() string {
	var b strings.Builder
	b.WriteString("ExternalIP DNS contract fixture report\n")
	fmt.Fprintf(&b, "  withdrawal-first lifecycle: %s\n", r.WithdrawalFirst)
	fmt.Fprintf(&b, "  registry prefix: %s (TXT encryption %s)\n", r.Prefix, r.TXTEncryption)
	fmt.Fprintf(&b, "  resolved source: %s\n", r.ResolvedSource)
	fmt.Fprintf(&b, "  image digest: %s\n", r.ImageDigest)
	fmt.Fprintf(&b, "  authority: %s\n", r.BINDVersion)
	b.WriteString("  checkpoints:\n")
	for _, cp := range r.Checkpoints {
		fmt.Fprintf(&b, "    %s (absent=%v): %d pass(es) in %s, last: %s\n",
			cp.Label, cp.Absent, cp.Passes, cp.Elapsed, cp.Detail)
		if cp.Err != nil {
			fmt.Fprintf(&b, "      error: %v\n", cp.Err)
		}
	}
	return b.String()
}

// bindVersion reports the named binary's version, honoring BIND9_BIN the
// same way the server package resolves the binary.
func bindVersion() string {
	bin := os.Getenv("BIND9_BIN")
	if bin == "" {
		bin, _ = exec.LookPath("named")
	}
	if bin == "" {
		return "named unavailable"
	}
	out, err := exec.Command(bin, "-v").Output()
	if err != nil {
		return "named unavailable: " + err.Error()
	}
	return strings.TrimSpace(string(out))
}

// resolvedSource reports the external-dns revision the module pins,
// read from the module's own go.mod: the build info of test binaries
// does not carry the dependency graph.
func resolvedSource() string {
	dir, err := os.Getwd()
	if err != nil {
		return "unknown: " + err.Error()
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			f, parseErr := modfile.Parse("go.mod", data, nil)
			if parseErr != nil {
				return "unknown (unparseable go.mod: " + parseErr.Error() + ")"
			}
			for _, r := range f.Replace {
				if r.Old.Path == externalDNSModule {
					return r.Old.Path + " => " + r.New.Path + "@" + r.New.Version
				}
			}
			for _, req := range f.Require {
				if req.Mod.Path == externalDNSModule {
					return req.Mod.Path + "@" + req.Mod.Version
				}
			}
			return externalDNSModule + " pin not found in " + filepath.Join(dir, "go.mod")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "unknown (go.mod not found)"
}
