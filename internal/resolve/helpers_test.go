package resolve

import yoestar "github.com/yoebuild/yoe/internal/starlark"

// hashesByName is ComputeAllHashes for a graph that holds one distro's
// build, with the result indexed by unit name.
func hashesByName(dag *DAG, arch, machine string, srcInputs SrcInputs, distro yoestar.Environment) (map[string]string, error) {
	hashes, err := ComputeAllHashes(dag, arch, machine, srcInputs, distro)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(hashes))
	for k, h := range hashes {
		out[k.Name] = h
	}
	return out, nil
}
