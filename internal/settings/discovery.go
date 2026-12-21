package settings

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/hostexec"
)

// A check only reports names the runtime can resolve. It never runs the
// listed CLI tools. Package previews do not even start Python.
type Availability struct {
	Found, Missing []string
}

func CheckCapabilities(ctx context.Context, packs []Bundle) map[string]Availability {
	result := map[string]Availability{}
	modules := map[string][]string{}
	for _, p := range packs {
		for _, e := range p.Entries {
			c := e.Capability
			if c == nil || e.Disabled {
				continue
			}
			a := Availability{}
			for _, name := range c.Commands {
				if _, err := exec.LookPath(name); err == nil {
					a.Found = append(a.Found, name)
				} else {
					a.Missing = append(a.Missing, name)
				}
			}
			result[e.Key] = a
			if len(c.Modules) > 0 {
				modules[c.Python] = append(modules[c.Python], c.Modules...)
			}
		}
	}
	if len(modules) == 0 {
		return result
	}
	// Batch top-level module lookups per configured interpreter, never per model request.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for python, names := range modules {
		modules[python] = discoverPython(ctx, python, names)
	}
	for _, p := range packs {
		for _, e := range p.Entries {
			c := e.Capability
			if c == nil || e.Disabled || len(c.Modules) == 0 {
				continue
			}
			a := result[e.Key]
			for _, m := range c.Modules {
				if slices.Contains(modules[c.Python], m) {
					a.Found = append(a.Found, c.Python+" import "+m)
				} else {
					a.Missing = append(a.Missing, m)
				}
			}
			result[e.Key] = a
		}
	}
	return result
}

func discoverPython(ctx context.Context, python string, names []string) []string {
	dir, err := os.MkdirTemp("", "ctf-tools-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil
	}
	const check = "import sys,importlib.util as u;print(' '.join(x for x in sys.argv[1:] if u.find_spec(x) is not None))"
	cmd, err := hostexec.Command(ctx, real, python, append([]string{"-B", "-P", "-c", check}, names...)...)
	if err != nil {
		return nil
	}
	data, err := cmd.Output()
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}
