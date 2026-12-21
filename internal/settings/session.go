package settings

import "maps"

// WithSessionModel changes only the selected role's binding for this turn.
// An empty override follows the live role settings, including its window.
func (c Config) WithSessionModel(role, override string) Config {
	if override == "" {
		return c
	}
	c.Agents = maps.Clone(c.Agents)
	r := c.Agents[role]
	r.Model = override
	c.Agents[role] = r
	return c
}
