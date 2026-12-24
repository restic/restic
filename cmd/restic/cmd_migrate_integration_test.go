package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

func TestMigrateUpgradeRepoV2StdinPassword(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	repository.TestSetLockTimeout(t, 0)

	err := withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		return runInit(ctx, InitOptions{RepositoryVersion: "1"}, gopts, nil, gopts.Term)
	})
	rtest.OK(t, err)

	migrateGopts := env.gopts
	migrateGopts.Password = ""
	migrateGopts.Quiet = false
	migrateGopts.Verbosity = 1

	stdin := io.NopCloser(strings.NewReader(env.gopts.Password + "\n"))
	var stdout, stderr bytes.Buffer

	err = withTermStatusRaw(stdin, &stdout, &stderr, migrateGopts, func(ctx context.Context, gopts global.Options) error {
		return runMigrate(ctx, MigrateOptions{}, gopts, []string{"upgrade_repo_v2"}, gopts.Term)
	})
	rtest.OK(t, err)

	out := stdout.String()
	rtest.Assert(t, strings.Contains(out, "checking repository integrity..."), "expected integrity check output, got:\n%s", out)
	rtest.Assert(t, strings.Contains(out, "migration upgrade_repo_v2: success"), "expected migration success output, got:\n%s", out)

	var repo *repository.Repository
	err = withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		repo, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.OK(t, err)
	rtest.Equals(t, uint(2), repo.Config().Version)
}

func TestOpenRepositoryWithKey(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	testRunInit(t, env.gopts)

	var origRepo *repository.Repository
	err := withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		origRepo, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.OK(t, err)

	emptyStdin := func() io.ReadCloser {
		return io.NopCloser(strings.NewReader(""))
	}

	keyOpts := env.gopts
	keyOpts.Password = ""
	keyOpts.Key = origRepo.Key()
	keyOpts.KeyID = origRepo.KeyID()

	var stdout, stderr bytes.Buffer
	var reopened *repository.Repository
	err = withTermStatusRaw(emptyStdin(), &stdout, &stderr, keyOpts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		reopened, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.OK(t, err)
	rtest.Equals(t, origRepo.Config().ID, reopened.Config().ID)
	rtest.Equals(t, origRepo.KeyID(), reopened.KeyID())

	noPwdOpts := keyOpts
	noPwdOpts.InsecureNoPassword = true
	err = withTermStatusRaw(emptyStdin(), &stdout, &stderr, noPwdOpts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		reopened, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.OK(t, err)
	rtest.Equals(t, origRepo.Config().ID, reopened.Config().ID)

	env2, cleanup2 := withTestEnvironment(t)
	defer cleanup2()
	testRunInit(t, env2.gopts)

	var wrongRepo *repository.Repository
	err = withTermStatus(t, env2.gopts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		wrongRepo, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.OK(t, err)

	wrongOpts := keyOpts
	wrongOpts.Key = wrongRepo.Key()
	wrongOpts.KeyID = wrongRepo.KeyID()
	err = withTermStatusRaw(emptyStdin(), &stdout, &stderr, wrongOpts, func(ctx context.Context, gopts global.Options) error {
		var openErr error
		_, openErr = global.OpenRepository(ctx, gopts, restic.NewNoopPrinter())
		return openErr
	})
	rtest.Assert(t, err != nil, "expected error when opening repository with wrong key")
	rtest.Assert(t, errors.IsFatal(err), "expected fatal error for wrong key, got %T: %v", err, err)
}
