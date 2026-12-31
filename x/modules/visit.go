package modules

import "github.com/goplus/llar/mod/module"

// Visit calls fn once per module in the MVS build list returned by Load.
// It uses DFS post-order traversal: leaves (modules with no deps) come first,
// the main module (root) comes last. The first error from fn stops the walk.
// Use Deps(m, mods) inside fn when the caller needs m's transitive dependencies.
//
// Example:
//
//	Graph: A -> B -> C, A -> D -> C
//	Input  (MVS BuildList): [A@1.0.0, B@1.2.0, C@1.2.0, D@1.0.0]
//	Output (build order):   [C@1.2.0, B@1.2.0, D@1.0.0, A@1.0.0]
func Visit(mods []*Module, fn func(*Module) error) error {
	if len(mods) == 0 {
		return nil
	}
	return postorder(mods[0], mods, fn)
}

// Resolve edges by path: B may require C@1 while MVS selected C@2.
func postorder(root *Module, mods []*Module, fn func(*Module) error) error {
	byPath := make(map[string]*Module, len(mods))
	for _, m := range mods {
		byPath[m.Path] = m
	}

	visited := make(map[string]bool)
	var visit func(*Module) error
	visit = func(m *Module) error {
		if visited[m.Path] {
			return nil
		}
		visited[m.Path] = true
		for _, dep := range m.Deps {
			if d, ok := byPath[dep.Path]; ok {
				if err := visit(d); err != nil {
					return err
				}
			}
		}
		return fn(m)
	}
	return visit(root)
}

// Deps returns root's transitive dependencies in DFS post-order, excluding root.
// Pass a root from mods and the full MVS build list returned by Load.
// Each module needs its own visited set. For example, B and D can share C,
// but D must still see C after the outer walk has finished visiting B.
//
// Case 1 - Simple:
//
//	Graph:  A -> B -> C -> D
//	Input:  targets=[A@1.0.0, B@1.2.0, C@1.2.0, D@1.0.0], mod=C@1.2.0
//	Output: [D@1.0.0]
//
// Case 2 - Diamond (MVS version selection):
//
//	Graph:  A -> B -> C, A -> D -> C   (MVS selects C@2.0.0)
//	Input:  targets=[A@1.0.0, B@1.2.0, C@2.0.0, D@1.0.0], mod=B@1.2.0
//	Output: [C@2.0.0]
//
// Case 3 - Diamond with transitive dep:
//
//	Graph:  A -> B -> C, A -> D -> C -> E   (MVS selects C@2.0.0)
//	Input:  targets=[A@1.0.0, B@1.2.0, C@2.0.0, D@1.0.0, E@1.0.0], mod=B@1.2.0
//	Output: [E@1.0.0, C@2.0.0]
//
// Case 4 - Multiple direct deps (alphabet order):
//
//	Graph:  A -> B -> C, A -> B -> D
//	Input:  targets=[A@1.0.0, B@1.2.0, C@1.1.0, D@1.0.0], mod=B@1.2.0
//	Output: [C@1.1.0, D@1.0.0]
//
// Case 5 - Dep ordering by topology:
//
//	Graph:  A -> B -> C -> D, A -> B -> D
//	Input:  targets=[A@1.0.0, B@1.2.0, C@1.1.0, D@1.2.0], mod=B@1.2.0
//	Output: [D@1.2.0, C@1.1.0]  (D before C because B depends on both D and C directly, while C depends on D transitively)
func Deps(root *Module, mods []*Module) []module.Version {
	var deps []module.Version
	postorder(root, mods, func(m *Module) error {
		if m.Path != root.Path {
			deps = append(deps, module.Version{Path: m.Path, Version: m.Version})
		}
		return nil
	})
	return deps
}
