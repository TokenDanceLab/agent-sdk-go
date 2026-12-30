package providers

import (
	"fmt"
	"maps"
	"slices"
)

// Catalog is an immutable collection of typed tools. Its zero value is empty.
type Catalog struct{ tools map[string]Function }

// With registers whole groups atomically. The receiver stays unchanged.
func (c Catalog) With(groups ...[]Function) (Catalog, error) {
	next := make(map[string]Function, len(c.tools))
	maps.Copy(next, c.tools)
	for _, group := range groups {
		for _, f := range group {
			if f.err != nil {
				return c, f.err
			}
			if f.invoke == nil {
				return c, ErrConfig
			}
			name := f.spec.Name
			if _, ok := next[name]; ok {
				return c, fmt.Errorf("%w: duplicate tool %s", ErrConfig, name)
			}
			next[name] = f
		}
	}
	return Catalog{tools: next}, nil
}

// Names lists registered names in lexical order.
func (c Catalog) Names() []string { return slices.Sorted(maps.Keys(c.tools)) }

// Select returns an ordered snapshot for NewAgent or Bind. An empty selection
// exposes no tools. Unknown or repeated names reject the entire selection.
func (c Catalog) Select(names ...string) ([]Function, error) {
	out := make([]Function, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		f, ok := c.tools[name]
		if !ok || seen[name] {
			return nil, fmt.Errorf("%w: unknown or repeated tool %q", ErrConfig, name)
		}
		seen[name] = true
		out = append(out, f)
	}
	return out, nil
}
