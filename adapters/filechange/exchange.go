package filechange

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/google/uuid"
)

type step struct {
	Expected, Staged                  stamp
	Desired                           [32]byte
	Temp, Dest, Label                 string
	Phase                             string
	Beside, Fallback, Remove, Success bool
	Problem                           Problem
	Items                             []int
	Trash                             stamp
	Restoring                         stamp
	Restored                          []stamp
}

func (s *Store) prepareStep(r *record, a *activeOrder, p step, data []byte) error {
	if !p.Remove {
		p.Desired = digest(data)
		if p.Desired != r.Local[a.Index].After {
			if err := s.sweep(int64(len(data))); err != nil {
				return err
			}
			if err := s.saveTarget(r, a.Index, data); err != nil {
				return err
			}
		}
	}
	p.Temp = ".breans-" + uuid.NewString() + ".tmp"
	p.Phase = "staging"
	a.Step = &p
	if err := s.save(r); err != nil {
		return err
	}
	return s.stop("step_recorded")
}

func (s *Store) mutate(ctx context.Context, r *record, a *activeOrder, t target) error {
	for {
		p := a.Step
		switch p.Phase {
		case "staging":
			if err := s.stage(ctx, r, a, t); err != nil {
				return err
			}
		case "ready":
			if err := s.install(ctx, r, a, t); err != nil {
				return err
			}
		case "rollback":
			if err := s.rollback(ctx, r, a, t); err != nil {
				return err
			}
		case "fallback":
			if err := s.cleanTemp(r, a, t); err != nil {
				return err
			}
			p.Temp, p.Dest = ".breans-"+uuid.NewString()+".tmp", ""
			p.Expected, p.Staged, p.Trash = stamp{}, stamp{}, stamp{}
			p.Beside, p.Fallback, p.Label, p.Phase = true, true, "исправленная версия", "staging"
			if err := s.save(r); err != nil {
				return err
			}
		case "done":
			return nil
		default:
			return errors.New("filechange: unknown exchange phase")
		}
	}
}

func (s *Store) stage(ctx context.Context, r *record, a *activeOrder, t target) error {
	p := a.Step
	if err := s.authorize(ctx, t, nil, false); err != nil {
		return s.failStep(r, p, err)
	}
	if p.Beside {
		name, err := s.freeName(t, p.Label)
		if err != nil {
			return s.failStep(r, p, err)
		}
		p.Dest = name
	} else {
		p.Dest = t.base
	}
	if !p.Remove {
		kind := "target"
		if p.Desired == r.Local[a.Index].After {
			kind = "after"
		}
		data, err := s.beforeOrAfter(r, kind, a.Index, p.Desired)
		if err != nil {
			return s.failStep(r, p, err)
		}
		if err := s.stageNew(ctx, r, a, t, data); err != nil {
			return err
		}
		if p.Phase == "done" || p.Phase == "fallback" {
			return nil
		}
	}
	p.Phase = "ready"
	if err := s.save(r); err != nil {
		return err
	}
	return s.stop("staged")
}

func (s *Store) stageNew(ctx context.Context, r *record, a *activeOrder, t target, data []byte) error {
	p := a.Step
	if _, err := statAt(t.dir, p.Temp); err == nil {
		// A partial staging file is discarded only if its descriptor identity was recorded.
		info, err := statAt(t.dir, p.Temp)
		if err != nil {
			return err
		}
		if p.Staged.ID != (identity{}) && info.id == p.Staged.ID && info.regular && info.links == 1 {
			if err := unlink(t.dir, p.Temp); err != nil {
				return err
			}
		} else if err := s.keepConflict(r, a, t, p.Temp); err != nil {
			return err
		}
		p.Temp, p.Staged = ".breans-"+uuid.NewString()+".tmp", stamp{}
		if err := s.save(r); err != nil {
			return err
		}
	} else if !absent(err) {
		return s.failStep(r, p, err)
	}
	if p.Expected != (stamp{}) {
		_, live, err := snapshot(t.dir, t.base, true)
		if err != nil {
			return s.failStep(r, p, err)
		}
		if live != p.Expected {
			return s.failStep(r, p, &Fault{Problem: FileChanged})
		}
	}
	targetWrite := func(id identity) error {
		p.Staged = stamp{ID: id, SHA: p.Desired}
		if err := s.save(r); err != nil {
			return err
		}
		return s.stop("temp_opened")
	}
	state, err := stageFile(ctx, t, p.Temp, data, p.Expected, targetWrite)
	if err != nil {
		// Errors after recording the descriptor may be an interrupted write or test stop.
		if p.Staged != (stamp{}) {
			return err
		}
		if p.Expected != (stamp{}) && noExchange(err) {
			return s.startFallback(r, p)
		}
		return s.failStep(r, p, err)
	}
	p.Staged = state
	return nil
}

func (s *Store) install(ctx context.Context, r *record, a *activeOrder, t target) error {
	p := a.Step
	if err := t.stillThere(); err != nil {
		return err
	}
	if p.Remove {
		return s.removeCreated(ctx, r, a, t)
	}
	temp, err := observed(t.dir, p.Temp)
	if err != nil {
		return err
	}
	live, err := observed(t.dir, p.Dest)
	if err != nil {
		if temp == p.Staged {
			return s.failStep(r, p, err)
		}
		return err
	}
	if p.Expected == (stamp{}) {
		return s.installNew(ctx, r, p, t, temp, live)
	}
	if temp.ID == p.Staged.ID && temp != p.Staged {
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}
	if temp != p.Staged {
		// The contents under the temporary name prove what was displaced, even if the live name was saved again afterward.
		if temp == p.Expected {
			info, err := statAt(t.dir, p.Temp)
			if err != nil {
				return err
			}
			if !info.protected {
				return s.completeStep(r, p, t, temp)
			}
		}
		if temp == (stamp{}) {
			return s.failStep(r, p, &Fault{Problem: FileChanged})
		}
		p.Phase = "rollback"
		if err := s.save(r); err != nil {
			return err
		}
		return s.stop("rollback_recorded")
	}

	if live != p.Expected {
		p.Trash = p.Staged
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}
	if err := s.beforeMutation(ctx, t); err != nil {
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	if err := s.stop("before_exchange"); err != nil {
		return err
	}
	if err := t.stillThere(); err != nil {
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	if current, err := observed(t.dir, p.Temp); err != nil || current != p.Staged {
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}

	err = s.swap(t.dir, p.Temp, p.Dest)
	if noExchange(err) {
		return s.startFallback(r, p)
	}
	if err != nil {
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	return s.stop("exchanged")
}

func (s *Store) startFallback(r *record, p *step) error {
	p.Phase, p.Trash = "fallback", p.Staged
	return s.save(r)
}

func (s *Store) installNew(ctx context.Context, r *record, p *step, t target, temp, live stamp) error {
	if live == p.Staged && temp == (stamp{}) {
		return s.completeStep(r, p, t, stamp{})
	}
	if temp != p.Staged || live != (stamp{}) {
		p.Trash = p.Staged
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}
	if err := s.beforeMutation(ctx, t); err != nil {
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	if err := s.stop("before_publish"); err != nil {
		return err
	}
	if err := t.stillThere(); err != nil {
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	if current, err := observed(t.dir, p.Temp); err != nil || current != p.Staged {
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}

	if err := renameNew(t.dir, p.Temp, p.Dest); err != nil {
		if p.Beside && errors.Is(err, os.ErrExist) {
			name, nameErr := s.freeName(t, p.Label)
			if nameErr != nil {
				return s.failStep(r, p, nameErr)
			}
			p.Dest = name
			return s.save(r)
		}
		p.Trash = p.Staged
		return s.failStep(r, p, err)
	}
	return s.stop("published")
}

func (s *Store) removeCreated(ctx context.Context, r *record, a *activeOrder, t target) error {
	p := a.Step
	held, err := observed(t.dir, p.Temp)
	if err != nil {
		return err
	}
	if held != (stamp{}) {
		if held == p.Expected {
			return s.completeStep(r, p, t, held)
		}
		if err := s.keepConflict(r, a, t, p.Temp); err != nil {
			return err
		}
		if err := renameNew(t.dir, p.Temp, p.Dest); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}
	_, live, err := snapshot(t.dir, p.Dest, true)
	if err != nil {
		return s.failStep(r, p, err)
	}
	if live != p.Expected {
		return s.failStep(r, p, &Fault{Problem: FileChanged})
	}
	if err := s.beforeMutation(ctx, t); err != nil {
		return s.failStep(r, p, err)
	}
	if err := s.stop("before_removal"); err != nil {
		return err
	}
	if err := t.stillThere(); err != nil {
		return s.failStep(r, p, err)
	}
	if err := renameNew(t.dir, p.Dest, p.Temp); err != nil {
		return s.failStep(r, p, err)
	}
	return s.stop("removed")
}

func (s *Store) rollback(ctx context.Context, r *record, a *activeOrder, t target) error {
	p := a.Step
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		temp, err := observed(t.dir, p.Temp)
		if err != nil {
			return err
		}
		if p.Restoring != (stamp{}) && p.Restoring != temp {
			p.Restored = append(p.Restored, p.Restoring)
			p.Restoring = stamp{}
		}
		if temp == p.Staged || slices.Contains(p.Restored, temp) {
			p.Trash = temp
			return s.failStep(r, p, &Fault{Problem: FileChanged})
		}
		if temp == (stamp{}) {
			return s.failStep(r, p, &Fault{Problem: FileChanged})
		}
		if err := s.keepConflict(r, a, t, p.Temp); err != nil {
			return err
		}
		// Restoring records which version is going back before exchanging the two names.
		// If a writer changed our inode in place, the original staged bytes are gone.
		// Once that newer version is restored, the other name holds an already archived version.
		p.Restoring = temp
		if err := s.save(r); err != nil {
			return err
		}
		if err := s.stop("before_rollback"); err != nil {
			return err
		}
		if err := t.stillThere(); err != nil {
			return err
		}
		err = s.swap(t.dir, p.Temp, p.Dest)
		if absent(err) {
			err = renameNew(t.dir, p.Temp, p.Dest)
			if err == nil {
				if err := syncDirectory(t.dir); err != nil {
					return err
				}
				return s.failStep(r, p, &Fault{Problem: FileChanged})
			}
		}
		if err != nil {
			return err
		}
		if err := syncDirectory(t.dir); err != nil {
			return err
		}
		if err := s.stop("rolled_back"); err != nil {
			return err
		}
	}
}

func (s *Store) beforeMutation(ctx context.Context, t target) error {
	if err := s.authorize(ctx, t, nil, false); err != nil {
		return err
	}
	if t.editorOpen(s.now) {
		return &Fault{Problem: FileOpen}
	}
	return nil
}

func (s *Store) failStep(r *record, p *step, err error) error {
	failure, _ := errors.AsType[*Fault](filesystemFault(err))
	p.Phase, p.Problem = "done", failure.Problem
	return s.save(r)
}

func (s *Store) completeStep(r *record, p *step, t target, trash stamp) error {
	if err := syncDirectory(t.dir); err != nil {
		return err
	}
	p.Phase, p.Success, p.Trash = "done", true, trash
	if p.Fallback {
		p.Problem = SystemDenied
	}
	if err := s.save(r); err != nil {
		return err
	}
	return s.stop("exchange_recorded")
}

func (s *Store) freeName(t target, label string) (string, error) {
	for n := 1; n <= 1000; n++ {
		name := besideName(t.base, label, n)
		path := filepath.Join(filepath.Dir(t.real), name)
		if err := s.checkName(t.folder.Path, path); err != nil {
			return "", err
		}
		if _, err := statAt(t.dir, name); absent(err) {
			return name, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", &Fault{Problem: FileProtected}
}

func (s *Store) keepConflict(r *record, a *activeOrder, t target, name string) error {
	state, err := observed(t.dir, name)
	if err != nil {
		return err
	}
	r.Conflicts = true
	if err := s.save(r); err != nil {
		return err
	}
	dir := filepath.Join(s.dir, r.ID)
	archive := fmt.Sprintf("conflict-%d-%x-%x-%x", a.Index+1, state.ID.Device, state.ID.Inode, state.SHA)
	var data []byte
	if state.Opaque {
		archive += ".json"
		data, err = json.Marshal(struct {
			File      string
			Temporary string
			State     stamp
		}{t.real, name, state})
	} else {
		var read stamp
		data, read, err = snapshot(t.dir, name, false)
		if err == nil && read != state {
			return &Fault{Problem: FileChanged}
		}
	}
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(dir, archive)); absent(err) {
		return durable(dir, archive, data)
	} else {
		return err
	}
}

func (s *Store) cleanTemp(r *record, a *activeOrder, t target) error {
	p := a.Step
	temp, err := observed(t.dir, p.Temp)
	if err != nil {
		return err
	}
	if temp == (stamp{}) {
		return nil
	}
	if temp != p.Trash || temp.Opaque {
		return s.keepConflict(r, a, t, p.Temp)
	}
	if err := unlink(t.dir, p.Temp); err != nil && !absent(err) {
		return err
	}
	return syncDirectory(t.dir)
}

func (s *Store) cleanStep(r *record, a *activeOrder, t target) error {
	if err := s.cleanTemp(r, a, t); err != nil {
		return err
	}
	path := s.blob(r.ID, "target", a.Index)
	if err := os.Remove(path); err != nil && !absent(err) {
		return err
	}
	if err := syncPath(filepath.Dir(path)); err != nil {
		return err
	}
	return s.stop("cleaned")
}
