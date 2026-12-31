package resolve

import (
	"fmt"
	"io"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// DescribeOptions carries the inputs that decide a unit's content-addressed
// hash. They must match what the build executor passes to ComputeAllHashes,
// or the hash Describe prints keys nothing: machine and the source state
// each gate lines in the hash, so an empty machine and no source inputs
// produce a hash no build will ever write.
type DescribeOptions struct {
	// Arch is the target architecture the hash is computed for.
	Arch string

	// Machine is the machine the hash is computed for; it scopes
	// machine-specific units and feeds the hash directly.
	Machine string

	// SrcInputs reports a unit's current source state (dev-mode HEAD sha,
	// working-tree diff sha). Supplied by the build package, which owns
	// the on-disk layout; nil means "no source state", which is only
	// correct when nothing has been built.
	SrcInputs SrcInputs
}

// Describe prints detailed information about a unit as built for the
// distro its key names, including the hash that build is cached under.
func Describe(w io.Writer, proj *yoestar.Project, key yoestar.UnitKey, opts DescribeOptions) error {
	arch := opts.Arch

	dag, err := BuildGraph(proj, []yoestar.UnitKey{key})
	if err != nil {
		return err
	}
	node := dag.Nodes[key]
	unit := node.Unit

	hashes, err := ComputeAllHashes(dag, arch, opts.Machine, opts.SrcInputs)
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
	for _, out := range unit.OutputDepKeys() {
		fmt.Fprintf(w, "Output dep:   %s (built for %s)\n", out.Name, out.Environment)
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

// Refs prints what depends on a given unit (reverse dependencies), among
// the units visible to the distro its key names and whatever those need
// from other distros' builds.
func Refs(w io.Writer, proj *yoestar.Project, key yoestar.UnitKey, direct bool) error {
	dag, err := BuildDAG(proj, key.Environment)
	if err != nil {
		return err
	}
	node, ok := dag.Nodes[key]
	if !ok {
		return fmt.Errorf("unit %q not found for %s", key.Name, key.Environment)
	}
	name := dag.Label(key)

	rdeps, heading := node.Rdeps, "Direct dependents of %s:\n"
	if !direct {
		if rdeps, err = dag.RdepsOf(key); err != nil {
			return err
		}
		heading = "All dependents of %s (transitive):\n"
	}
	if len(rdeps) == 0 {
		fmt.Fprintf(w, "Nothing depends on %s\n", name)
		return nil
	}
	fmt.Fprintf(w, heading, name)
	for _, rdep := range rdeps {
		fmt.Fprintf(w, "  %s [%s]\n", dag.Label(rdep), dag.Nodes[rdep].Unit.Class)
	}
	return nil
}

// Graph prints the dependency graph in text or DOT format: the units
// visible to env and whatever they need from other distros' builds, or,
// when filter names a unit, that unit and what it depends on. A graph
// that holds units of more than one distro prints distro-qualified names.
func Graph(w io.Writer, proj *yoestar.Project, env yoestar.Environment, format string, filter *yoestar.UnitKey) error {
	var dag *DAG
	var err error
	if filter != nil {
		dag, err = BuildGraph(proj, []yoestar.UnitKey{*filter})
	} else {
		dag, err = BuildDAG(proj, env)
	}
	if err != nil {
		return err
	}

	order, err := dag.TopologicalSort()
	if err != nil {
		return err
	}

	if format == "dot" {
		return graphDOT(w, dag, order)
	}
	return graphText(w, dag, order)
}

func graphText(w io.Writer, dag *DAG, order []yoestar.UnitKey) error {
	qualified := len(dag.Environments()) > 1
	for _, key := range order {
		edges := dag.Nodes[key].edges()
		if len(edges) == 0 {
			fmt.Fprintf(w, "%s\n", LabelFor(key, qualified))
			continue
		}
		labels := make([]string, len(edges))
		for i, e := range edges {
			labels[i] = LabelFor(e, qualified)
		}
		fmt.Fprintf(w, "%s → %s\n", LabelFor(key, qualified), strings.Join(labels, ", "))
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

func graphDOT(w io.Writer, dag *DAG, order []yoestar.UnitKey) error {
	fmt.Fprintln(w, "digraph deps {")
	fmt.Fprintln(w, "  rankdir=LR;")

	qualified := len(dag.Environments()) > 1
	for _, key := range order {
		node := dag.Nodes[key]
		name := LabelFor(key, qualified)
		label := fmt.Sprintf("%s\\n%s", name, node.Unit.Version)
		shape := "box"
		if node.Unit.Class == "image" {
			shape = "box3d"
		}
		fmt.Fprintf(w, "  %q [label=%q, shape=%s];\n", name, label, shape)
		for _, dep := range node.edges() {
			fmt.Fprintf(w, "  %q -> %q;\n", name, LabelFor(dep, qualified))
		}
	}

	fmt.Fprintln(w, "}")
	return nil
}
