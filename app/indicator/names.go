package indicator

import "slices"

// Names returns the names of the enabled indicators of the catalog, sorted. Error
// messages use it to list the valid names.
func (c Catalog) Names() []string {
	names := make([]string, 0, len(c.specs))
	for name, s := range c.specs {
		if s.Enabled {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
