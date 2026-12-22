package tfc_trigger

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/zapier/tfbuddy/pkg/utils"
)

// classContentCheck checks an MR's commit against what a class's
// allowedChanges and requiredFiles ask, reading each file it needs once for
// every class it checks.
type classContentCheck struct {
	t        *TFCTrigger
	affected []*TFCWorkspace

	changes     []tfChange
	changesRead bool
	exists      map[string]bool
}

// blocker returns why the MR's commit does not fit class's allowedChanges or
// requiredFiles, completing "it fits the paths of class X, but ...", or ""
// when it fits. A class with neither reads nothing.
func (c *classContentCheck) blocker(ctx context.Context, class *AutoModeClass) (string, error) {
	if len(class.RequiredFiles) > 0 {
		workspaces := slices.Clone(c.affected)
		slices.SortFunc(workspaces, func(a, b *TFCWorkspace) int { return strings.Compare(a.Name, b.Name) })
		for _, ws := range workspaces {
			for _, name := range class.RequiredFiles {
				file := path.Join(ws.Dir, name)
				ok, err := c.fileExists(ctx, file)
				if err != nil {
					return "", err
				}
				if !ok {
					return fmt.Sprintf("workspace %s has no `%s` at commit %s", ws.Name, file, shortSHA(c.t.GetCommitSHA())), nil
				}
			}
		}
	}
	if len(class.AllowedChanges) > 0 {
		changes, err := c.terraformChanges(ctx)
		if err != nil {
			return "", err
		}
		for _, ch := range changes {
			if !changeAllowed(ch, class.AllowedChanges) {
				return fmt.Sprintf("it %s, which the class does not allow", ch.describe()), nil
			}
		}
	}
	return "", nil
}

// fileExists reports whether file exists at the trigger's commit. A file
// GitLab refuses to read counts as missing.
func (c *classContentCheck) fileExists(ctx context.Context, file string) (bool, error) {
	if ok, seen := c.exists[file]; seen {
		return ok, nil
	}
	_, err := c.t.gl.GetRepoFile(ctx, c.t.GetProjectNameWithNamespace(), file, c.t.GetCommitSHA())
	if err != nil && !errors.Is(err, utils.ErrPermanent) {
		return false, fmt.Errorf("could not read %s at commit %s: %w", file, shortSHA(c.t.GetCommitSHA()), err)
	}
	if c.exists == nil {
		c.exists = map[string]bool{}
	}
	c.exists[file] = err == nil
	return err == nil, nil
}

// terraformChanges returns how every Terraform file the MR changes differs
// between its merge base and the trigger's commit. Other files are not
// compared: the class paths decide them.
func (c *classContentCheck) terraformChanges(ctx context.Context) ([]tfChange, error) {
	if c.changesRead {
		return c.changes, nil
	}
	t := c.t
	mrc, err := t.gl.GetMergeRequestChanges(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace())
	if err != nil {
		return nil, fmt.Errorf("could not list the MR's changes: %w", err)
	}
	if !strings.EqualFold(mrc.HeadSHA, t.GetCommitSHA()) {
		// GitLab updates an MR's diff shortly after a push; until then, the
		// files it lists are another commit's.
		return nil, fmt.Errorf("the MR's diff is for commit %s, not %s", shortSHA(mrc.HeadSHA), shortSHA(t.GetCommitSHA()))
	}
	read := func(file, ref string) ([]byte, *tfChange, error) {
		b, err := t.gl.GetRepoFile(ctx, t.GetProjectNameWithNamespace(), file, ref)
		switch {
		case errors.Is(err, utils.ErrPermanent):
			return nil, &tfChange{File: file, Kind: tfFileUnreadable, Detail: fmt.Sprintf("at %s: %v", shortSHA(ref), err)}, nil
		case err != nil:
			return nil, nil, fmt.Errorf("could not read %s at %s: %w", file, shortSHA(ref), err)
		}
		return b, nil, nil
	}
	var changes []tfChange
	for _, f := range mrc.Files {
		if !isTerraformFile(f.NewPath) && !isTerraformFile(f.OldPath) {
			continue
		}
		switch {
		case f.Renamed:
			changes = append(changes, tfChange{File: fmt.Sprintf("%s` to `%s", f.OldPath, f.NewPath), Kind: tfFileRenamed})
			continue
		case f.New:
			changes = append(changes, tfChange{File: f.NewPath, Kind: tfFileAdded})
			continue
		case f.Deleted:
			changes = append(changes, tfChange{File: f.OldPath, Kind: tfFileDeleted})
			continue
		}
		base, unreadable, err := read(f.OldPath, mrc.BaseSHA)
		if err != nil {
			return nil, err
		}
		if unreadable != nil {
			changes = append(changes, *unreadable)
			continue
		}
		head, unreadable, err := read(f.NewPath, t.GetCommitSHA())
		if err != nil {
			return nil, err
		}
		if unreadable != nil {
			changes = append(changes, *unreadable)
			continue
		}
		changes = append(changes, diffTerraformFile(f.NewPath, base, head)...)
	}
	c.changes, c.changesRead = changes, true
	return changes, nil
}
