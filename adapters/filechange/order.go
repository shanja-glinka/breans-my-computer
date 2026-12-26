package filechange

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// Apply takes an order to install the prepared versions.
func (s *Store) Apply(ctx context.Context, id, orderID string) (Result, error) {
	return s.execute(ctx, Order{ID: id, OrderID: orderID, Do: ApplyMode})
}

// Undo takes an order to return selected items, all items, or to make a copy.
func (s *Store) Undo(ctx context.Context, id, orderID string, items []int, mode Mode) (Result, error) {
	if mode != UndoMode && mode != UndoHere && mode != UndoCopy {
		return Result{}, inputFault("Выбери действие для возврата.")
	}
	return s.execute(ctx, Order{ID: id, OrderID: orderID, Do: mode, Items: slices.Clone(items)})
}

func (s *Store) execute(ctx context.Context, order Order) (Result, error) {
	if !validID(order.ID) || !validID(order.OrderID) || len(order.Items) > MaxItems {
		return Result{}, inputFault("Выбери правки из карточки.")
	}
	// The active order is durable even while another process holds the journal lock.
	if r, err := s.read(order.ID); err == nil && r.Active != nil && r.Active.OrderID != order.OrderID {
		for _, got := range r.Results {
			if got.OrderID == order.OrderID {
				return got, nil
			}
		}
		return Result{}, ErrPreviousOrder
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	r, err := s.read(order.ID)
	if errors.Is(err, os.ErrNotExist) {
		return Result{ID: order.ID, OrderID: order.OrderID, State: Failed, Problem: VersionGone}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return s.runOrder(ctx, r, order, false)
}

// Recover completes interrupted orders using their durable step and the actual names on disk.
func (s *Store) Recover(ctx context.Context) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.clearPreparations(); err != nil {
		return err
	}

	records, err := s.all()
	if err != nil {
		return err
	}
	var failures []error
	for _, r := range records {
		if r.Active != nil {
			if _, err := s.runOrder(ctx, r, r.Active.Order, r.Active.Direct); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (s *Store) startOrder(r *record, order Order, direct bool) error {
	a := &activeOrder{Order: order, Direct: direct, Result: Result{ID: r.ID, OrderID: order.OrderID, State: Working}}
	if p := s.refuseOrder(r, a); p != "" {
		a.Result.Problem = p
		a.Index = len(r.Files)
	}

	r.Active = a
	return s.save(r)
}

func (s *Store) runOrder(ctx context.Context, r *record, order Order, direct bool) (Result, error) {
	for _, got := range r.Results {
		if got.OrderID == order.OrderID {
			return got, nil
		}
	}
	if r.Active != nil && r.Active.OrderID != order.OrderID {
		return Result{}, ErrPreviousOrder
	}
	if r.Active == nil {
		if err := s.startOrder(r, order, direct); err != nil {
			return Result{}, err
		}
	}
	if err := s.stop("order_recorded"); err != nil {
		return Result{}, err
	}
	a := r.Active
	for a.Index < len(r.Files) {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if err := s.runFile(ctx, r, a); err != nil {
			return Result{}, err
		}
		a.Index++
		if err := s.save(r); err != nil {
			return Result{}, err
		}
		if err := s.stop("file_recorded"); err != nil {
			return Result{}, err
		}
	}
	return s.finishOrder(r, a)
}

func (s *Store) refuseOrder(r *record, a *activeOrder) Problem {
	now := s.now()
	if r.Gone || (a.Do == ApplyMode && now.Sub(r.At) >= WaitingFor) || (a.Do != ApplyMode && !now.Before(r.UndoUntil)) {
		return VersionGone
	}
	if (a.Do == ApplyMode && r.State != Waiting) || (a.Do != ApplyMode && r.State != Applied) {
		return CheckFailed
	}
	for _, n := range a.Items {
		if n <= 0 || n > len(r.Items) {
			return CheckFailed
		}
	}
	return ""
}

func (s *Store) finishOrder(r *record, a *activeOrder) (Result, error) {
	got := a.Result
	got.State = Applied
	if got.Problem != "" && !got.Beside {
		got.State = Failed
	}
	if a.Do == ApplyMode {
		if slices.ContainsFunc(r.Files, func(f File) bool { return f.Applied }) {
			r.State, r.Why, got.State = Applied, "", Applied
		} else if a.Direct {
			switch got.Problem {
			case FileOpen:
				r.Why = OpenInEditor
			case ReadOnly, FolderRefused, NoWindow, AsksOnComputer:
				r.Why = FolderReadOnly
			default:
				r.Why = ChangedWhilePreparing
			}
		}
	}

	got.Files = publicChange(r).Files
	got.Returned = slices.Clone(r.Returned)
	if !a.Direct {
		r.Results = append(r.Results, got)
	}
	r.Active = nil
	if err := s.save(r); err != nil {
		return Result{}, err
	}
	return got, s.stop("result_recorded")
}

func (s *Store) runFile(ctx context.Context, r *record, a *activeOrder) error {
	i := a.Index
	file, local := &r.Files[i], &r.Local[i]
	if a.Step == nil && a.Do != ApplyMode && (!file.Applied || !slices.ContainsFunc(r.Items, func(item Item) bool {
		return item.File == file.N && (len(a.Items) == 0 || slices.Contains(a.Items, item.N)) && !slices.Contains(r.Returned, item.N)
	})) {
		return nil
	}
	path := file.Path
	if a.Do != ApplyMode && local.CopyPath != "" && a.Do != UndoCopy {
		path = local.CopyPath
	}
	t, err := s.orderTarget(*file, *local, path)
	if err != nil {
		if a.Step != nil && a.Step.Phase != "" {
			return err
		}
		recordProblem(a, file, err)
		return nil
	}
	defer t.close()
	if a.Step == nil {
		file.Problem = ""
		if err := s.authorize(ctx, t, func() {
			if !a.Direct && a.Do == ApplyMode && s.opt.OnWorking != nil {
				working := a.Result
				working.State, working.Problem = Working, AsksOnComputer
				s.opt.OnWorking(ctx, working)
			}
		}, a.Do == ApplyMode); err != nil {
			recordProblem(a, file, err)
			return nil
		}
		if t.editorOpen(s.now) {
			recordProblem(a, file, &Fault{Problem: FileOpen})
			return nil
		}
		p, data, err := s.plan(r, a, t)
		if err != nil {
			recordProblem(a, file, err)
			return nil
		}
		if err := s.prepareStep(r, a, p, data); err != nil {
			if a.Step == nil {
				recordProblem(a, file, err)
				return nil
			}
			return err
		}
	}
	if err := s.mutate(ctx, r, a, t); err != nil {
		return err
	}
	p := a.Step
	if p.Problem != "" {
		recordProblem(a, file, &Fault{Problem: p.Problem})
	}
	if p.Success {
		s.recordSuccess(r, a, t)
	}
	if err := s.cleanStep(r, a, t); err != nil {
		return err
	}
	a.Step = nil
	return nil
}

func (s *Store) orderTarget(f File, local localFile, path string) (target, error) {
	folder, err := s.opt.Folder(f.Folder)
	if err != nil {
		return target{}, err
	}
	if folder.Path != local.FolderPath {
		return target{}, &Fault{Problem: FolderMoved}
	}
	// The journal holds the resolved relative name. It must not be redirected through a new link.
	t, err := s.resolve(folder, path, true)
	if err != nil {
		return target{}, err
	}
	parent, err := t.dir.Stat()
	root, rootErr := t.root.Stat(".")
	if err != nil || rootErr != nil || identityOf(parent) != local.Parent || identityOf(root) != local.Directory ||
		t.real != filepath.Join(local.FolderPath, path) {
		t.close()
		return target{}, &Fault{Problem: FolderMoved}
	}
	return t, nil
}

func (s *Store) authorize(ctx context.Context, t target, beforeAsk func(), canAsk bool) error {
	if err := t.stillThere(); err != nil {
		return err
	}
	f, err := s.opt.Folder(t.folder.Name)
	if err != nil {
		return err
	}
	info, err := t.root.Stat(".")
	if err != nil || f.Holds == nil || !f.Holds(info) || f.Path != t.folder.Path {
		return &Fault{Problem: FolderMoved}
	}
	if f.Writable {
		return nil
	}
	if !canAsk || s.opt.AskWrite == nil {
		return &Fault{Problem: ReadOnly}
	}
	if beforeAsk != nil {
		beforeAsk()
	}
	if err := s.opt.AskWrite(ctx, f); err != nil {
		return err
	}
	return s.authorize(ctx, t, nil, false)
}

func recordProblem(a *activeOrder, file *File, err error) {
	failure, _ := errors.AsType[*Fault](filesystemFault(err))
	file.Problem = failure.Problem
	if a.Result.Problem == "" {
		a.Result.Problem = failure.Problem
	}
}

func (s *Store) recordSuccess(r *record, a *activeOrder, t target) {
	file, local, p := &r.Files[a.Index], &r.Local[a.Index], a.Step
	switch {
	case p.Beside:
		path, _ := inFolder(t.folder.Path, filepath.Join(filepath.Dir(t.real), p.Dest))
		a.Result.NewFile = path
		a.Result.Beside = p.Fallback
		if a.Do == ApplyMode {
			file.Applied = true
			local.CopyPath, local.CopyStamp = path, p.Staged
		}
	case a.Do == ApplyMode:
		file.Applied = true
		local.Now = p.Staged
	default:
		local.Now = p.Staged
		if p.Remove {
			local.CopyPath, local.CopyStamp = "", stamp{}
		}
		local.Rebased = local.Rebased || a.Do == UndoHere
		r.Returned = append(r.Returned, p.Items...)
		slices.Sort(r.Returned)
		r.Returned = slices.Compact(r.Returned)
	}
}
