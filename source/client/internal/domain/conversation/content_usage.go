package conversation

// ContentUsage is what a tree spends of the bounds of a message (09 §6): the nodes it counts against [MaxContentNodes],
// the cells of its tables against [MaxTableCells] and its charts against [MaxChartsPerMessage].
type ContentUsage struct {
	// Nodes is the nodes of the tree, as Validate counts them.
	Nodes int
	// TableCells is the cells of all tables.
	TableCells int
	// Charts is the chart blocks.
	Charts int
}

// Usage counts what the tree spends of the bounds of a message.
func (c Content) Usage() ContentUsage {
	var u ContentUsage
	var walk func(nodes []Node)
	walk = func(nodes []Node) {
		for _, n := range nodes {
			u.Nodes++
			switch n.Kind {
			case NodeChart:
				u.Charts++
			case NodeTableHeaderCell, NodeTableCell:
				u.TableCells++
			}
			walk(n.Children)
		}
	}
	walk(c.Blocks)
	return u
}
