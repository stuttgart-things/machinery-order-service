// Package delivery writes an order's files to the GitOps repository through
// the GitHub API and follows its pull request. It never clones: the commit is
// built from the base branch with the git data API (tree + commit + ref), so
// the service needs no disk and no git binary.
//
// Every commit carries an "Order-Id: <id>" trailer. The trailer is how the
// service recognises its own branch and pull request on a retry, and how an
// Order can be found again from git.
package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/google/go-github/v84/github"

	"github.com/stuttgart-things/machinery-order-service/internal/layout"
)

// TrailerKey is the commit trailer naming the order.
const TrailerKey = "Order-Id"

// AttemptTrailerKey tells deliveries of one order on the same branch apart
// (Request.Attempt).
const AttemptTrailerKey = "Order-Attempt"

// File is one file of an order. Delete removes it instead (a teardown):
// Content is ignored, and its entry in a kustomization.yaml next to it goes
// as well.
type File struct {
	Path    string
	Content string
	Delete  bool
	// Replace changes a file that exists on the base branch (adopt, change): its
	// content there must still have the hex SHA-256 BaseSHA256, and no
	// kustomization.yaml is touched.
	Replace    bool
	BaseSHA256 string
	// Upsert writes a file whether or not it is on the base branch (a VM
	// resize run, which an earlier change may have left): an existing file
	// is overwritten and its kustomization left alone, a new one gets its
	// entry.
	Upsert bool
	// LegacyPath is where this file would have been before the XR kind went
	// into the file name (#38). The file is taken as well when LegacyPath
	// exists on the base branch with an object of the same apiVersion group,
	// kind and name as this file's XR, as the file name alone said before; a
	// different kind there is no conflict.
	LegacyPath string
}

// Request is one order to deliver as a pull request.
type Request struct {
	// Repository is owner/name.
	Repository string
	BaseBranch string
	Branch     string
	Title      string
	Body       string
	OrderID    string
	Files      []File
	// Labels are added to the pull request.
	Labels []string
	// Attempt, when set, tells deliveries of one order on the same branch
	// apart (change-claim/<xr> for each change, ADR 0009): the commit
	// carries "Order-Attempt: <attempt>" too, and only a commit with the same
	// attempt is this delivery's.
	Attempt string
}

// Result is what Open did.
type Result struct {
	CommitSHA      string
	PRNumber       int
	PRURL          string
	Kustomizations []string
}

// PRState is a pull request as GitHub reports it.
type PRState struct {
	// State is open, closed or merged.
	State    string
	URL      string
	HeadSHA  string
	MergeSHA string
}

// Deliverer is what the controller needs from git. *GitHub implements it.
type Deliverer interface {
	Open(ctx context.Context, r Request) (*Result, error)
	PullRequest(ctx context.Context, repository string, number int) (*PRState, error)
	Close(ctx context.Context, repository string, number int, branch string) error
	// DeleteBranch deletes a branch; a branch that is gone already is fine.
	DeleteBranch(ctx context.Context, repository, branch string) error
	// Contains reports whether commit sha is head or one of its ancestors.
	Contains(ctx context.Context, repository, sha, head string) (bool, error)
	Checks(ctx context.Context, repository, sha string) (*Checks, error)
	Merge(ctx context.Context, repository string, number int, sha, method string) error
	// Comment adds a comment to pull request number (an approval or
	// rejection through the API, docs/adr/0007-approval.md).
	Comment(ctx context.Context, repository string, number int, body string) error
}

// Checks is the state of a commit's check runs and commit statuses.
type Checks struct {
	// Total counts the check runs and statuses.
	Total int
	// Pending and Failed name the runs/statuses not done or not passed
	// (success, neutral and skipped pass). A check name whose newest run was
	// cancelled is Pending as "name (cancelled)" and also in Cancelled: a
	// cancel says nothing about the change (#59).
	Pending   []string
	Failed    []string
	Cancelled []string
}

// NotMergeableError: GitHub refused the merge (conflict, head moved,
// branch protection).
type NotMergeableError struct{ Msg string }

func (e *NotMergeableError) Error() string { return e.Msg }

// ConflictError means the order cannot be delivered as it is: a file or the
// branch is taken by something else. Retrying does not help.
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

// GitHub delivers through the GitHub API.
type GitHub struct {
	Client *github.Client
}

// New returns a GitHub deliverer for the API at apiURL ("" = api.github.com)
// using httpClient, whose transport adds the token.
func New(apiURL string, httpClient *http.Client) (*GitHub, error) {
	c := github.NewClient(httpClient)
	if apiURL != "" && strings.TrimRight(apiURL, "/") != "https://api.github.com" {
		u, err := url.Parse(strings.TrimRight(apiURL, "/") + "/")
		if err != nil {
			return nil, fmt.Errorf("GitHub API URL: %w", err)
		}
		c.BaseURL = u
	}
	return &GitHub{Client: c}, nil
}

func split(repository string) (string, string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("repository must be owner/name, got %q", repository)
	}
	return owner, name, nil
}

func notFound(resp *github.Response, err error) bool {
	if err == nil {
		return false
	}
	var er *github.ErrorResponse
	if errors.As(err, &er) && er.Response != nil && er.Response.StatusCode == http.StatusNotFound {
		return true
	}
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

// HasTrailer reports whether a commit message carries "Order-Id: id".
func HasTrailer(message, id string) bool { return hasKV(message, TrailerKey, id) }

func hasKV(message, key, value string) bool {
	for _, line := range strings.Split(message, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), key) && strings.TrimSpace(v) == value {
			return true
		}
	}
	return false
}

// CommitMessage is the title plus the Order-Id trailer.
func CommitMessage(title, id string) string {
	return title + "\n\n" + TrailerKey + ": " + id + "\n"
}

// commitMessage is CommitMessage plus the attempt trailer when r has one.
func commitMessage(r Request) string {
	m := CommitMessage(r.Title, r.OrderID)
	if r.Attempt != "" {
		m += AttemptTrailerKey + ": " + r.Attempt + "\n"
	}
	return m
}

func (g *GitHub) commitIsOurs(ctx context.Context, owner, repo, sha string, r Request) (bool, error) {
	c, _, err := g.Client.Git.GetCommit(ctx, owner, repo, sha)
	if err != nil {
		return false, fmt.Errorf("reading commit %s: %w", sha, err)
	}
	m := c.GetMessage()
	return HasTrailer(m, r.OrderID) && (r.Attempt == "" || hasKV(m, AttemptTrailerKey, r.Attempt)), nil
}

// Open delivers r as a pull request. It is idempotent: a branch or pull
// request that is already the order's own (Order-Id trailer) is reused, so
// the controller may call it again after a partial failure.
func (g *GitHub) Open(ctx context.Context, r Request) (*Result, error) {
	owner, repo, err := split(r.Repository)
	if err != nil {
		return nil, err
	}
	if r.Branch == "" || r.BaseBranch == "" || r.OrderID == "" || len(r.Files) == 0 {
		return nil, errors.New("delivery: branch, base branch, order ID and files are required")
	}

	// 1. A pull request of this order exists already.
	prs, _, err := g.Client.PullRequests.List(ctx, owner, repo, &github.PullRequestListOptions{
		State: "all", Head: owner + ":" + r.Branch, Base: r.BaseBranch,
	})
	if err != nil {
		return nil, fmt.Errorf("listing pull requests of %s: %w", r.Branch, err)
	}
	for _, pr := range prs {
		ours, err := g.commitIsOurs(ctx, owner, repo, pr.GetHead().GetSHA(), r)
		if err != nil {
			return nil, err
		}
		if ours && pr.GetState() == "closed" && pr.MergedAt == nil {
			// An earlier attempt, closed unmerged (a withdrawn teardown):
			// not this delivery.
			continue
		}
		if ours {
			if err := g.label(ctx, owner, repo, pr.GetNumber(), r.Labels); err != nil {
				return nil, err
			}
			return &Result{CommitSHA: pr.GetHead().GetSHA(), PRNumber: pr.GetNumber(), PRURL: pr.GetHTMLURL()}, nil
		}
		if pr.GetState() == "open" {
			return nil, &ConflictError{Msg: fmt.Sprintf("branch %s has an open pull request of another order: %s", r.Branch, pr.GetHTMLURL())}
		}
	}

	// 2. The branch exists: ours (a retry after the push), a leftover of a
	// merged order (#20), or taken.
	res := &Result{}
	sha, err := g.branchHead(ctx, owner, repo, r.Branch)
	if err != nil {
		return nil, err
	}
	if sha != "" {
		ours, err := g.commitIsOurs(ctx, owner, repo, sha, r)
		if err != nil {
			return nil, err
		}
		if ours {
			res.CommitSHA = sha
		} else {
			stale, err := g.stale(ctx, r, sha)
			if err != nil {
				return nil, err
			}
			if !stale {
				return nil, &ConflictError{Msg: fmt.Sprintf("branch %s exists already and is not this order's, with commits not on %s", r.Branch, r.BaseBranch)}
			}
			if err := g.DeleteBranch(ctx, r.Repository, r.Branch); err != nil {
				return nil, err
			}
		}
	}
	if res.CommitSHA == "" {
		if err := g.commit(ctx, owner, repo, r, res); err != nil {
			return nil, err
		}
	}

	// 3. The pull request.
	pr, _, err := g.Client.PullRequests.Create(ctx, owner, repo, &github.NewPullRequest{
		Title: github.Ptr(r.Title),
		Head:  github.Ptr(r.Branch),
		Base:  github.Ptr(r.BaseBranch),
		Body:  github.Ptr(r.Body),
	})
	if err != nil {
		return nil, fmt.Errorf("opening the pull request: %w", err)
	}
	res.PRNumber, res.PRURL = pr.GetNumber(), pr.GetHTMLURL()
	if err := g.label(ctx, owner, repo, res.PRNumber, r.Labels); err != nil {
		return nil, err
	}
	return res, nil
}

// branchHead is the SHA branch points to, "" when there is no such branch.
func (g *GitHub) branchHead(ctx context.Context, owner, repo, branch string) (string, error) {
	ref, resp, err := g.Client.Git.GetRef(ctx, owner, repo, "heads/"+branch)
	if notFound(resp, err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading branch %s: %w", branch, err)
	}
	return ref.GetObject().GetSHA(), nil
}

// stale reports whether a branch that is not the order's is a leftover:
// step 1 found no open pull request on it, and its head is on the base
// branch, so deleting it loses nothing (#20).
func (g *GitHub) stale(ctx context.Context, r Request, head string) (bool, error) {
	owner, repo, err := split(r.Repository)
	if err != nil {
		return false, err
	}
	base, _, err := g.Client.Git.GetRef(ctx, owner, repo, "heads/"+r.BaseBranch)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", r.BaseBranch, err)
	}
	return g.Contains(ctx, r.Repository, head, base.GetObject().GetSHA())
}

// checkLegacy refuses f when its LegacyPath exists at ref with an object of
// the same apiVersion group, kind and name as f's XR (#38). No file there,
// or one that does not parse, is no conflict: it names no XR to collide
// with, and f has a name of its own. A directory there is a conflict, as
// read reports it (TestOpenLegacyPathEdges).
func (g *GitHub) checkLegacy(ctx context.Context, owner, repo string, f File, ref, baseBranch string) error {
	if f.LegacyPath == "" || f.LegacyPath == f.Path {
		return nil
	}
	exists, current, err := g.read(ctx, owner, repo, f.LegacyPath, ref)
	if err != nil || !exists {
		return err
	}
	if d, ok := sameObject(f.Content, current); ok {
		return &ConflictError{Msg: fmt.Sprintf("%s exists already on %s with the %s %s: the name is taken", f.LegacyPath, baseBranch, d.Kind, d.Name)}
	}
	return nil
}

// sameObject reports the XR of content (the document naming its own file,
// else the first) when other holds an object of the same apiVersion group,
// kind and name. Content that does not parse is no match.
func sameObject(content, other string) (layout.Document, bool) {
	docs, err := layout.SplitDocuments(content)
	if err != nil || len(docs) == 0 {
		return layout.Document{}, false
	}
	xr := docs[0]
	for _, d := range docs {
		if d.Annotations[layout.AnnotationSourcePath] != "" {
			xr = d
			break
		}
	}
	others, err := layout.SplitDocuments(other)
	if err != nil {
		return layout.Document{}, false
	}
	group := func(apiVersion string) string { g, _, _ := strings.Cut(apiVersion, "/"); return g }
	for _, d := range others {
		if d.Kind == xr.Kind && d.Name == xr.Name && group(d.APIVersion) == group(xr.APIVersion) {
			return xr, true
		}
	}
	return layout.Document{}, false
}

func (g *GitHub) label(ctx context.Context, owner, repo string, number int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	if _, _, err := g.Client.Issues.AddLabelsToIssue(ctx, owner, repo, number, labels); err != nil {
		return fmt.Errorf("labelling pull request #%d: %w", number, err)
	}
	return nil
}

// commit builds the order's commit on top of the base branch and creates the
// branch.
func (g *GitHub) commit(ctx context.Context, owner, repo string, r Request, res *Result) error {
	baseRef, _, err := g.Client.Git.GetRef(ctx, owner, repo, "heads/"+r.BaseBranch)
	if err != nil {
		return fmt.Errorf("reading %s: %w", r.BaseBranch, err)
	}
	baseSHA := baseRef.GetObject().GetSHA()
	baseCommit, _, err := g.Client.Git.GetCommit(ctx, owner, repo, baseSHA)
	if err != nil {
		return fmt.Errorf("reading %s: %w", baseSHA, err)
	}

	var entries []*github.TreeEntry
	var files []File
	for _, f := range r.Files {
		if err := layout.ValidatePath(f.Path); err != nil {
			return &ConflictError{Msg: err.Error()}
		}
		exists, current, err := g.read(ctx, owner, repo, f.Path, baseSHA)
		if err != nil {
			return err
		}
		switch {
		case f.Upsert && exists:
			entries = append(entries, blob(f.Path, f.Content))
			continue // its kustomization lists it already
		case f.Replace && !exists:
			return &ConflictError{Msg: fmt.Sprintf("%s is not on %s any more", f.Path, r.BaseBranch)}
		case f.Replace:
			if sum := sha256.Sum256([]byte(current)); hex.EncodeToString(sum[:]) != f.BaseSHA256 {
				if r.Attempt != "" {
					return &ConflictError{Msg: fmt.Sprintf("%s changed on %s since the order last wrote it; change it in git or adopt it again", f.Path, r.BaseBranch)}
				}
				return &ConflictError{Msg: fmt.Sprintf("%s changed on %s since it was adopted; adopt it again", f.Path, r.BaseBranch)}
			}
			entries = append(entries, blob(f.Path, f.Content))
			continue // its kustomization lists it already
		case f.Delete && !exists:
			continue // gone already
		case f.Delete:
			entries = append(entries, &github.TreeEntry{Path: github.Ptr(f.Path), Mode: github.Ptr("100644"), Type: github.Ptr("blob")})
		case exists:
			return &ConflictError{Msg: fmt.Sprintf("%s exists already on %s: the name is taken", f.Path, r.BaseBranch)}
		default:
			if err := g.checkLegacy(ctx, owner, repo, f, baseSHA, r.BaseBranch); err != nil {
				return err
			}
			entries = append(entries, blob(f.Path, f.Content))
		}
		files = append(files, f)
	}
	if len(files) == 0 && len(entries) == 0 {
		return &ConflictError{Msg: fmt.Sprintf("nothing to remove: none of the files is on %s any more", r.BaseBranch)}
	}

	// The kustomization next to each file gets its entry, as in create-vm,
	// or loses it for a deleted file.
	kustomizations, originals := map[string]string{}, map[string]string{}
	var order []string
	for _, f := range files {
		dir := path.Dir(f.Path)
		for _, n := range layout.KustomizationNames {
			kp := path.Join(dir, n)
			raw, seen := kustomizations[kp]
			if !seen {
				var exists bool
				exists, raw, err = g.read(ctx, owner, repo, kp, baseSHA)
				if err != nil {
					return err
				}
				if !exists {
					continue
				}
				originals[kp] = raw
				order = append(order, kp)
			}
			var after string
			if f.Delete {
				after = removeEntry(raw, path.Base(f.Path))
			} else if after, _, err = layout.AppendEntry(kp, raw, path.Base(f.Path)); err != nil {
				return &ConflictError{Msg: err.Error()}
			}
			kustomizations[kp] = after
			break
		}
	}
	for _, kp := range order {
		if kustomizations[kp] == originals[kp] {
			continue // a deleted file it did not list
		}
		entries = append(entries, blob(kp, kustomizations[kp]))
		res.Kustomizations = append(res.Kustomizations, kp)
	}

	tree, _, err := g.Client.Git.CreateTree(ctx, owner, repo, baseCommit.GetTree().GetSHA(), entries)
	if err != nil {
		return fmt.Errorf("creating the tree: %w", err)
	}
	commit, _, err := g.Client.Git.CreateCommit(ctx, owner, repo, github.Commit{
		Message: github.Ptr(commitMessage(r)),
		Tree:    tree,
		Parents: []*github.Commit{{SHA: github.Ptr(baseSHA)}},
	}, nil)
	if err != nil {
		return fmt.Errorf("creating the commit: %w", err)
	}
	if _, _, err := g.Client.Git.CreateRef(ctx, owner, repo, github.CreateRef{Ref: "refs/heads/" + r.Branch, SHA: commit.GetSHA()}); err != nil {
		return fmt.Errorf("creating branch %s: %w", r.Branch, err)
	}
	res.CommitSHA = commit.GetSHA()
	return nil
}

// removeEntry drops the resources entry for filename from a kustomization,
// as hack/claim-deletion.py does in the fleet repo.
func removeEntry(raw, filename string) string {
	re := regexp.MustCompile(`^\s*-\s+(\./)?` + regexp.QuoteMeta(filename) + `\s*(#.*)?$`)
	lines := strings.Split(raw, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !re.MatchString(l) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func blob(p, content string) *github.TreeEntry {
	return &github.TreeEntry{Path: github.Ptr(p), Mode: github.Ptr("100644"), Type: github.Ptr("blob"), Content: github.Ptr(content)}
}

// read returns whether p exists at ref and its content.
func (g *GitHub) read(ctx context.Context, owner, repo, p, ref string) (bool, string, error) {
	fc, dir, resp, err := g.Client.Repositories.GetContents(ctx, owner, repo, p, &github.RepositoryContentGetOptions{Ref: ref})
	if notFound(resp, err) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("reading %s: %w", p, err)
	}
	if fc == nil {
		if dir != nil {
			return true, "", &ConflictError{Msg: fmt.Sprintf("%s is a directory", p)}
		}
		return false, "", nil
	}
	content, err := fc.GetContent()
	if err != nil {
		return false, "", fmt.Errorf("decoding %s: %w", p, err)
	}
	return true, content, nil
}

// PullRequest reads a pull request.
func (g *GitHub) PullRequest(ctx context.Context, repository string, number int) (*PRState, error) {
	owner, repo, err := split(repository)
	if err != nil {
		return nil, err
	}
	pr, _, err := g.Client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return nil, fmt.Errorf("reading pull request #%d: %w", number, err)
	}
	st := &PRState{State: pr.GetState(), URL: pr.GetHTMLURL(), HeadSHA: pr.GetHead().GetSHA()}
	if pr.GetMerged() {
		st.State = "merged"
		st.MergeSHA = pr.GetMergeCommitSHA()
	}
	return st, nil
}

// Close closes the pull request and deletes its branch.
func (g *GitHub) Close(ctx context.Context, repository string, number int, branch string) error {
	owner, repo, err := split(repository)
	if err != nil {
		return err
	}
	if number > 0 {
		if _, _, err := g.Client.PullRequests.Edit(ctx, owner, repo, number, &github.PullRequest{State: github.Ptr("closed")}); err != nil {
			return fmt.Errorf("closing pull request #%d: %w", number, err)
		}
	}
	return g.DeleteBranch(ctx, repository, branch)
}

// DeleteBranch deletes branch; 404 and 422 (gone already) are fine.
func (g *GitHub) DeleteBranch(ctx context.Context, repository, branch string) error {
	if branch == "" {
		return nil
	}
	owner, repo, err := split(repository)
	if err != nil {
		return err
	}
	resp, err := g.Client.Git.DeleteRef(ctx, owner, repo, "heads/"+branch)
	if err != nil && !notFound(resp, err) && (resp == nil || resp.StatusCode != http.StatusUnprocessableEntity) {
		return fmt.Errorf("deleting branch %s: %w", branch, err)
	}
	return nil
}

// Contains reports whether sha is head or an ancestor of it.
func (g *GitHub) Contains(ctx context.Context, repository, sha, head string) (bool, error) {
	if sha == "" || head == "" {
		return false, nil
	}
	if sha == head {
		return true, nil
	}
	owner, repo, err := split(repository)
	if err != nil {
		return false, err
	}
	cmp, resp, err := g.Client.Repositories.CompareCommits(ctx, owner, repo, sha, head, nil)
	if notFound(resp, err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("comparing %s...%s: %w", sha, head, err)
	}
	s := cmp.GetStatus()
	return s == "identical" || s == "ahead", nil
}

// Checks reads the check runs and commit statuses of sha. Of the check runs
// only the newest per name counts (#59): GitHub's filter=latest dedupes per
// check suite, and every workflow run is a suite of its own, so a workflow
// that ran twice for one sha (e.g. on opened and on labeled, the second
// cancelling the first) leaves a cancelled and a finished run of the same
// name. Newest = highest id; ids grow with creation, a re-run gets a new one.
func (g *GitHub) Checks(ctx context.Context, repository, sha string) (*Checks, error) {
	owner, repo, err := split(repository)
	if err != nil {
		return nil, err
	}
	c := &Checks{}
	newest := map[string]*github.CheckRun{}
	var order []string
	opts := &github.ListCheckRunsOptions{Filter: github.Ptr("latest"), ListOptions: github.ListOptions{PerPage: 100}}
	for {
		runs, resp, err := g.Client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, opts)
		if err != nil {
			return nil, fmt.Errorf("reading check runs of %s: %w", short(sha), err)
		}
		for _, cr := range runs.CheckRuns {
			prev, seen := newest[cr.GetName()]
			if !seen {
				order = append(order, cr.GetName())
			}
			if !seen || cr.GetID() > prev.GetID() {
				newest[cr.GetName()] = cr
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, name := range order {
		cr := newest[name]
		c.Total++
		switch {
		case cr.GetStatus() != "completed":
			c.Pending = append(c.Pending, name)
		case cr.GetConclusion() == "success" || cr.GetConclusion() == "neutral" || cr.GetConclusion() == "skipped":
		case cr.GetConclusion() == "cancelled":
			c.Pending = append(c.Pending, name+" (cancelled)")
			c.Cancelled = append(c.Cancelled, name)
		default:
			c.Failed = append(c.Failed, name+" ("+cr.GetConclusion()+")")
		}
	}
	st, _, err := g.Client.Repositories.GetCombinedStatus(ctx, owner, repo, sha, &github.ListOptions{PerPage: 100})
	if err != nil {
		return nil, fmt.Errorf("reading commit statuses of %s: %w", short(sha), err)
	}
	for _, s := range st.Statuses {
		c.Total++
		switch s.GetState() {
		case "success":
		case "pending":
			c.Pending = append(c.Pending, s.GetContext())
		default:
			c.Failed = append(c.Failed, s.GetContext()+" ("+s.GetState()+")")
		}
	}
	return c, nil
}

// Merge merges pull request number with method, only while its head is sha.
func (g *GitHub) Merge(ctx context.Context, repository string, number int, sha, method string) error {
	owner, repo, err := split(repository)
	if err != nil {
		return err
	}
	_, resp, err := g.Client.PullRequests.Merge(ctx, owner, repo, number, "", &github.PullRequestOptions{SHA: sha, MergeMethod: method})
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusConflict) {
			return &NotMergeableError{Msg: fmt.Sprintf("pull request #%d is not mergeable: %v", number, err)}
		}
		return fmt.Errorf("merging pull request #%d: %w", number, err)
	}
	return nil
}

// Comment adds a comment to pull request number.
func (g *GitHub) Comment(ctx context.Context, repository string, number int, body string) error {
	owner, repo, err := split(repository)
	if err != nil {
		return err
	}
	if _, _, err := g.Client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{Body: github.Ptr(body)}); err != nil {
		return fmt.Errorf("commenting on pull request #%d: %w", number, err)
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
