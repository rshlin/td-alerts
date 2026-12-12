package worker

import "sort"

// Unknown lists the wanted symbols the server rejected as unknown on this connection.
func (c *Client) Unknown() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.conn != nil {
		for s := range c.conn.unknown {
			if _, ok := c.wanted[s]; ok {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Subscribed lists the symbols the server confirmed on the current connection.
func (c *Client) Subscribed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.conn != nil {
		for s := range c.conn.subscribed {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
