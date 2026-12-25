package safefile

// SetAfterCheck installs a hook on d that runs between the check of an entry and its open.
func (d *Dir) SetAfterCheck(f func(name string)) { d.afterCheck = f }
