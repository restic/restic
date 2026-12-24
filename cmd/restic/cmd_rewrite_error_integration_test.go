package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/filter"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
	"github.com/restic/restic/internal/ui/progress"
)

func TestRewriteStopsAfterTreeEncodingError(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()
	testRunInit(t, env.gopts)
	// Keep an unknown field in a tree to trigger the rewrite round-trip guard.
	var originalIDs restic.IDs
	rtest.OK(t, withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		printer := progress.NewTerminalPrinter(false, gopts.Verbosity, gopts.Term)
		ctx, repo, unlock, err := openWithExclusiveLock(ctx, gopts, false, printer)
		if err != nil {
			return err
		}
		defer unlock()
		var treeID restic.ID
		err = repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
			var err error
			treeID, _, _, err = uploader.SaveBlob(ctx, restic.TreeBlob, []byte("{\"nodes\":[],\"future\":true}\n"), restic.ID{}, false)
			return err
		})
		if err != nil {
			return err
		}
		for i := range 8 {
			sn := &data.Snapshot{Time: time.Unix(int64(i), 0), Paths: []string{"/test"}, Tree: &treeID}
			id, err := data.SaveSnapshot(ctx, repo, sn)
			if err != nil {
				return err
			}
			originalIDs = append(originalIDs, id)
		}
		return nil
	}))

	opts := RewriteOptions{
		ExcludePatternOptions: filter.ExcludePatternOptions{Excludes: []string{"foo"}},
		Forget:                true,
	}
	err := withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		return runRewrite(ctx, opts, gopts, nil, gopts.Term)
	})
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "cannot encode tree"), "expected tree encoding error, got %v", err)
	rtest.Equals(t, restic.NewIDSet(originalIDs...), restic.NewIDSet(testRunList(t, env.gopts, "snapshots")...))
	rtest.Equals(t, 0, len(testRunList(t, env.gopts, "locks")))
}
