package resolve

import (
	"fmt"
	"io"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// DescribeOptions carries the inputs that decide a unit's content-addressed
// hash. They must match what the build executor passes to ComputeAllHashes,
// or the hash Describe prints keys nothing: distro, machine and the source
// state each gate lines in the hash, so a distro-less DAG with an empty
// machine and no source inputs produces a hash no build will ever write.
type DescribeOptions struct {
	// Arch is the target architecture the hash is computed for.
	Arch string

	// Machine is the machine the hash is computed for; it scopes
	// machine-specific units and feeds the hash directly.
	Machine string

	// Distro is the effective distro whose view the DAG is built against.
	// A distro-less DAG resolves each unit's deps by its own tag rather
	// than the consuming image's, which yields different hashes.
	Environment yoestar.Environment

	// SrcInputs reports a unit's current source state (dev-mode HEAD sha,
	// working-tree diff sha). Supplied by the build package, which owns
	// the on-disk layout; nil means "no source state", which is only
	// correct when nothing has been built.
	SrcInputs SrcInputs
}

// Describe prints detailed information about a unit. AnyUnit
// suffices — describe surfaces source/version metadata that's
// stable across modules (the distro-specific build artifact, if
// any, lives off-Project).
func Describe(w io.Writer, proj *yoestar.Project, name string, opts DescribeOptions) error {
	unit := proj.AnyUnit(name)
	if unit == nil {
		return fmt.Errorf("unit %q not found", name)
	}
	arch := opts.Arch

	dag, err := BuildDAG(proj, opts.Environment)
	if err != nil {
		return err
	}

	hashes, err := ComputeAllHashes(dag, arch, opts.Machine, opts.SrcInputs, opts.Environment)
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "Unit:         %s\n", unit.Name)
	fmt.Fprintf(w, "Version:      %s\n", unit.Version)
	fmt.Fprintf(w, "Class:        %s\n", unit.Class)
	if unit.Description != "" {
		fmt.Fprintf(w, "Description:  %s\n", unit.Description)
	}
	if unit.License != "" {
		fmt.Fprintf(w, "License:      %s\n", unit.License)
	}
	if unit.Source != "" {
		fmt.Fprintf(w, "Source:       %s\n", unit.Source)
	}
	if unit.SHA256 != "" {
		fmt.Fprintf(w, "SHA256:       %s\n", unit.SHA256)
	}

	if len(unit.Deps) > 0 {
		fmt.Fprintf(w, "Build deps:   %s\n", strings.Join(unit.Deps, ", "))
	}
	if len(unit.RuntimeDeps) > 0 {
		fmt.Fprintf(w, "Runtime deps: %s\n", strings.Join(unit.RuntimeDeps, ", "))
	}
	key := dag.Key(name)
	if node, ok := dag.Nodes[key]; ok {
		for _, c := range node.Cross {
			fmt.Fprintf(w, "Cross-distro: %s (built for %s)\n", c.Unit, c.Environment)
		}
	}

	// A unit the selected machine cannot boot was never resolved, so its
	// hash is computed over an empty artifact list. Print it qualified
	// rather than bare — an unqualified hash invites comparison against a
	// real one, and it never keys a build for this machine.
	if unit.NotBuildable() {
		fmt.Fprintf(w, "Buildable:    no — %s\n", unit.UnbuildableMachineClause())
		fmt.Fprintf(w, "Input hash:   %s (not a build key — nothing was resolved)\n", hashes[key])
	} else {
		fmt.Fprintf(w, "Input hash:   %s\n", hashes[key])
	}
	fmt.Fprintf(w, "Architecture: %s\n", arch)

	if unit.Class == "image" {
		if unit.NotBuildable() {
			fmt.Fprintf(w, "Artifacts:    (not resolved for machine %q)\n", unit.UnbuildableMachine)
		} else if len(unit.Artifacts) > 0 {
			fmt.Fprintf(w, "Artifacts:    %s\n", strings.Join(unit.Artifacts, ", "))
		}
		if unit.Hostname != "" {
			fmt.Fprintf(w, "Hostname:     %s\n", unit.Hostname)
		}
	}

	return nil
}

// Refs prints what depends on a given unit (reverse dependencies).
func Refs(w io.Writer, proj *yoestar.Project, name string, direct bool) error {
	dag, err := BuildDAG(proj, "")
	if err != nil {
		return err
	}

	key := dag.Key(name)
	if _, ok := dag.Nodes[key]; !ok {
		return fmt.Errorf("unit %q not found", name)
	}

	if direct {
		node := dag.Nodes[key]
		if len(node.Rdeps) == 0 {
			fmt.Fprintf(w, "Nothing depends on %s\n", name)
			return nil
		}
		fmt.Fprintf(w, "Direct dependents of %s:\n", name)
		for _, rdep := range node.Rdeps {
			r := proj.AnyUnit(rdep.Name)
			if r == nil {
				continue
			}
			fmt.Fprintf(w, "  %s [%s]\n", rdep.Name, r.Class)
		}
	} else {
		rdeps, err := dag.RdepsOf(key)
		if err != nil {
			return err
		}
		if len(rdeps) == 0 {
			fmt.Fprintf(w, "Nothing depends on %s\n", name)
			return nil
		}
		fmt.Fprintf(w, "All dependents of %s (transitive):\n", name)
		for _, rdep := range rdeps {
			r := proj.AnyUnit(rdep.Name)
			if r == nil {
				continue
			}
			fmt.Fprintf(w, "  %s [%s]\n", rdep.Name, r.Class)
		}
	}

	return nil
}

// Graph prints the dependency graph in text or DOT format.
func Graph(w io.Writer, proj *yoestar.Project, format string, filter string) error {
	dag, err := BuildDAG(proj, "")
	if err != nil {
		return err
	}

	order, err := dag.TopologicalSort()
	if err != nil {
		return err
	}

	if format == "dot" {
		return graphDOT(w, dag, order, filter)
	}
	return graphText(w, dag, order, filter)
}

func graphText(w io.Writer, dag *DAG, order []yoestar.UnitKey, filter string) error {
	var keep map[yoestar.UnitKey]bool
	if filter != "" {
		// When filtering, show only the named unit and what it depends on.
		fkey := dag.Key(filter)
		deps, _ := dag.DepsOf(fkey)
		keep = map[yoestar.UnitKey]bool{fkey: true}
		for _, d := range deps {
			keep[d] = true
		}
	}
	for _, key := range order {
		if keep != nil && !keep[key] {
			continue
		}
		node := dag.Nodes[key]
		if len(node.Deps) == 0 {
			fmt.Fprintf(w, "%s\n", key.Name)
		} else {
			fmt.Fprintf(w, "%s → %s\n", key.Name, strings.Join(keyNames(node.Deps), ", "))
		}
	}
	return nil
}

// keyNames returns the unit names of keys, in order.
func keyNames(keys []yoestar.UnitKey) []string {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.Name
	}
	return names
}

func graphDOT(w io.Writer, dag *DAG, order []yoestar.UnitKey, filter string) error {
	fmt.Fprintln(w, "digraph deps {")
	fmt.Fprintln(w, "  rankdir=LR;")

	var nodes []yoestar.UnitKey
	if filter != "" {
		fkey := dag.Key(filter)
		deps, _ := dag.DepsOf(fkey)
		nodes = append([]yoestar.UnitKey{fkey}, deps...)
	} else {
		nodes = order
	}

	for _, key := range nodes {
		node := dag.Nodes[key]
		label := fmt.Sprintf("%s\\n%s", key.Name, node.Unit.Version)
		shape := "box"
		if node.Unit.Class == "image" {
			shape = "box3d"
		}
		fmt.Fprintf(w, "  %q [label=%q, shape=%s];\n", key.Name, label, shape)
		for _, dep := range node.Deps {
			fmt.Fprintf(w, "  %q -> %q;\n", key.Name, dep.Name)
		}
	}

	fmt.Fprintln(w, "}")
	return nil
}
