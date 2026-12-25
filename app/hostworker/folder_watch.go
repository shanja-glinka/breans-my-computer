package hostworker

import (
	"context"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/ownereventsv1"
)

// WatchedFolders counts the new files of the folders the owner asked to be told about. told keeps what was found as known.
type WatchedFolders interface {
	NewFiles(ctx context.Context, now time.Time) (found []ownereventsv1.FolderFiles, told func(context.Context) error, err error)
}

// FolderReports takes the counts to the server.
type FolderReports interface {
	ReportNewFiles(ctx context.Context, folders []ownereventsv1.FolderFiles) error
}

const (
	folderWatchEvery = time.Minute
	folderWatchCall  = 15 * time.Second
)

// WatchFolders tells the server how many files came to the folders the owner asked to watch (D-225 item 7), until ctx ends. It looks at the
// time of change of each folder once a minute and reads the folder only when that moved. No name of a file leaves the computer.
func WatchFolders(ctx context.Context, folders WatchedFolders, reports FolderReports, log *slog.Logger) {
	failing := false
	for {
		err := watchFoldersOnce(ctx, folders, reports)
		if err != nil && ctx.Err() == nil && !failing {
			log.WarnContext(ctx, "watched folders were not reported", slog.String("error", err.Error()))
		}
		failing = err != nil
		if !sleep(ctx, folderWatchEvery) {
			return
		}
	}
}

func watchFoldersOnce(ctx context.Context, folders WatchedFolders, reports FolderReports) error {
	ctx, cancel := context.WithTimeout(ctx, folderWatchCall)
	defer cancel()
	found, told, err := folders.NewFiles(ctx, time.Now())
	if err != nil || told == nil {
		return err
	}
	if len(found) > 0 {
		if err := reports.ReportNewFiles(ctx, found); err != nil {
			return err // the same batch goes again under its number
		}
	}
	return told(ctx)
}
