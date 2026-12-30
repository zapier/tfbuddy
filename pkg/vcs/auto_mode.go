package vcs

// ClassStatusName is the commit status TFBuddy posts on the head commit of an
// Auto Mode merge request. Auto Mode runs only in runner mode, so it starts
// with RunnerCommitStatusPrefix, and the pipeline gate, which skips runner
// statuses while runner mode is on, never waits on it.
const ClassStatusName = RunnerCommitStatusPrefix + "class"

// MRCommit is one commit on a merge request. The emails are git metadata
// declared by whoever made the commit, not a GitLab identity.
type MRCommit struct {
	SHA            string
	AuthorEmail    string
	CommitterEmail string
}

// ChangedFile is one file a merge request changes, as its diff lists it.
type ChangedFile struct {
	OldPath string
	NewPath string
	New     bool
	Deleted bool
	Renamed bool
}

// MRChanges are the files a merge request changes, and the two commits its
// diff is between: BaseSHA, the merge base, and HeadSHA.
type MRChanges struct {
	BaseSHA string
	HeadSHA string
	Files   []ChangedFile
}

// Paths returns the paths the merge request changes, as its file list names
// them: every file's path after the change and, for a renamed file, its path
// before too. A rename changes both directories, and moving a file out of a
// path is a change to that path.
func (c *MRChanges) Paths() []string {
	paths := make([]string, 0, len(c.Files))
	for _, f := range c.Files {
		paths = append(paths, f.NewPath)
		if f.Renamed {
			paths = append(paths, f.OldPath)
		}
	}
	return paths
}

// ClassStatus is the TFR/class commit status of an Auto Mode merge request.
type ClassStatus struct {
	Project         string // path with namespace
	CommitSHA       string
	MergeRequestIID int
	State           CommitState
	Description     string
}
