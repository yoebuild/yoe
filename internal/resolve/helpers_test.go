package resolve

import yoestar "github.com/yoebuild/yoe/internal/starlark"

// key is the key of a unit as built for alpine, the distro the
// single-distro tests in this package build their graphs for.
func key(name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: "alpine", Name: name}
}

// hashesByName is ComputeAllHashes for a graph that holds one distro's
// units, with the result indexed by unit name.
func hashesByName(dag *DAG, arch, machine string, srcInputs SrcInputs) (map[string]string, error) {
	hashes, err := ComputeAllHashes(dag, arch, machine, srcInputs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(hashes))
	for k, h := range hashes {
		out[k.Name] = h
	}
	return out, nil
}
