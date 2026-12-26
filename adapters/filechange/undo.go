package filechange

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

func (s *Store) plan(r *record, a *activeOrder, t target) (step, []byte, error) {
	i := a.Index
	f, local := r.Files[i], r.Local[i]
	if a.Do == ApplyMode {
		data, err := s.beforeOrAfter(r, "after", i, local.After)
		return step{Expected: local.Before}, data, err
	}
	if f.Created && a.Do == UndoCopy {
		return step{}, nil, &Fault{Problem: Depends}
	}
	var selected []int
	for _, item := range r.Items {
		if item.File == f.N && (len(a.Items) == 0 || slices.Contains(a.Items, item.N)) && !slices.Contains(r.Returned, item.N) {
			selected = append(selected, item.N)
		}
	}
	if f.Created || local.CopyPath != "" {
		expected := local.Now
		if local.CopyPath != "" {
			expected = local.CopyStamp
		}
		if a.Do != UndoCopy {
			return step{Expected: expected, Remove: true, Items: selected}, nil, nil
		}
	}
	before, err := s.beforeOrAfter(r, "before", i, local.Before.SHA)
	if err != nil {
		return step{}, nil, err
	}
	if a.Do == UndoCopy {
		return step{Beside: true, Label: "до правки " + r.At.Local().Format("02.01")}, before, nil
	}
	live, version, err := snapshot(t.dir, t.base, true)
	if err != nil {
		return step{}, nil, filesystemFault(err)
	}
	ext := extension(f.Path)
	p := step{Expected: version, Items: selected}
	if version.SHA != local.Now.SHA || local.Rebased || a.Do == UndoHere {
		if !isTable(ext) {
			return step{}, nil, &Fault{Problem: FileChanged}
		}
		out, err := undoInCurrent(ext, before, live, local.Edits, selected)
		if err != nil {
			return step{}, nil, err
		}
		if a.Do != UndoHere && version.SHA != local.Now.SHA {
			return step{}, nil, &Fault{Problem: FileChangedSameCells}
		}
		return p, out, nil
	}
	returned := append(slices.Clone(r.Returned), selected...)
	data, err := replay(ext, before, local.Edits, returned)
	if err != nil {
		return step{}, nil, &Fault{Problem: Depends}
	}
	return p, data, nil
}

func replay(ext string, before []byte, edits []edit, returned []int) ([]byte, error) {
	data := before
	if !isTable(ext) {
		for _, e := range edits {
			if slices.Contains(returned, e.N) {
				continue
			}
			if e.Text == nil || e.Text.Text == nil {
				return nil, &Fault{Problem: VersionGone}
			}
			out, _, basis, err := editText(ext, data, *e.Text)
			if err != nil || basis != e.Basis {
				return nil, &Fault{Problem: Depends}
			}
			data = out
		}
		return data, nil
	}
	return applyCells(ext, before, edits, func(e edit) (string, bool) { return e.After, !slices.Contains(returned, e.N) })
}

func applyCells(ext string, data []byte, edits []edit, selectValue func(edit) (string, bool)) ([]byte, error) {
	sheets := make(map[string][]officedoc.CellWrite)
	var order []string
	for _, e := range edits {
		value, use := selectValue(e)
		if !use {
			continue
		}
		if _, ok := sheets[e.Sheet]; !ok {
			order = append(order, e.Sheet)
		}
		row, col, ok := officedoc.ParseRef(e.Ref)
		if !ok {
			return nil, &Fault{Problem: CheckFailed}
		}
		sheets[e.Sheet] = append(sheets[e.Sheet], officedoc.CellWrite{Row: row, Col: col, Value: value})
	}
	for _, sheet := range order {
		next, _, err := setTable(ext, data, sheet, sheets[sheet])
		if err != nil {
			return nil, err
		}
		data = next
	}
	return data, nil
}

func undoInCurrent(ext string, before, live []byte, edits []edit, selected []int) ([]byte, error) {
	delim := delimiter(ext)
	diff, err := officedoc.DiffTable(before, live, delim)
	if err != nil || officedoc.Signed(live) {
		return nil, &Fault{Problem: FileChanged}
	}
	wanted := make(map[[2]string]edit, len(selected))
	for _, e := range edits {
		if !slices.Contains(selected, e.N) {
			continue
		}
		wanted[[2]string{e.Sheet, e.Ref}] = e
		if !slices.ContainsFunc(diff, func(d officedoc.CellDiff) bool {
			return d.Sheet == e.Sheet && d.Ref == e.Ref && !d.FormulaChanged && d.AfterValue == e.After &&
				d.BeforeValue == e.Before
		}) {
			return nil, &Fault{Problem: FileChanged}
		}
	}
	out, err := applyCells(ext, live, edits, func(e edit) (string, bool) { return e.Before, slices.Contains(selected, e.N) })
	if err != nil {
		return nil, &Fault{Problem: CheckFailed}
	}
	check, err := officedoc.DiffTable(live, out, delim)
	if err != nil || len(check) != len(wanted) {
		return nil, &Fault{Problem: CheckFailed}
	}
	for _, d := range check {
		e, ok := wanted[[2]string{d.Sheet, d.Ref}]
		if !ok || d.FormulaChanged || d.AfterValue != e.Before || !strings.EqualFold(d.Ref, e.Ref) {
			return nil, &Fault{Problem: CheckFailed}
		}
	}
	return out, nil
}

func (s *Store) saveTarget(r *record, i int, out []byte) error {
	if err := s.put(r.ID, "target", i, out); err != nil {
		return filesystemFault(err)
	}
	return nil
}

func absent(err error) bool { return errors.Is(err, os.ErrNotExist) }
