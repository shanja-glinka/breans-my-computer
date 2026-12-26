package projectjobs

import "context"

// StopOf asks the jobs of the copy at dir that is names to end and waits for them until ctx ends. It returns nil only when none of them has a process
// any more. The other jobs of the copy go on.
func (s *Service) StopOf(ctx context.Context, dir string, is func(Request) bool) error {
	return s.end(ctx, func(r Request) bool { return r.Folder == dir && is(r) })
}
