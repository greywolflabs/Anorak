// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Outside sources of Drive search (issue 486, docs/anorak/design.md "Docs
// and artifacts"): a person's own websites, searched in their own Drive and in the repos they link them to. Every call
// a person makes takes their own source IDs only; a source's login is never handed back.

var (
	ErrDocSourceNotExist   = util.NewNotExistErrorf("no such source")
	ErrDocSourceExists     = util.NewAlreadyExistErrorf("you already have a source with that name")
	ErrDocSourcesOff       = util.NewPermissionDeniedErrorf("outside sources are turned off")
	ErrDocSourceLimit      = util.NewPermissionDeniedErrorf("you have as many sources as [anorak.docs] MAX_SOURCES allows")
	ErrDocSourcePermission = util.NewPermissionDeniedErrorf("only an admin of the repository links or unlinks its sources")
)

const (
	DocSourcePageCap   = 500 // a new source's page cap
	docSourceNameMax   = 100
	docSourceErrorMax  = 255
	docSourceUserLimit = "anorak_docs_sources_user_"
)

// DocSourcesOn reports whether u may have outside sources: a person who can sign in, while they are on.
func DocSourcesOn(u *user_model.User) bool {
	return u != nil && u.IsIndividual() && u.IsActive && !u.ProhibitLogin && setting.AnorakDocs.OutsideSourcesOn()
}

// DocSourceForm is what a person sets on a source. Login nil keeps the saved login; one with Kind "" removes it. A
// library (Kind kiwix) takes no login, page cap or refresh: its catalog is read again daily. A git repository (Kind
// git) takes a branch, a folder and a token as its login.
type DocSourceForm struct {
	Kind    string // "" for a website
	Name    string
	Address string
	Login   *source.Login
	PageCap int    // 0 for DocSourcePageCap
	Refresh string // "" for daily
	Branch  string // git: "" for the default branch
	Folder  string // git: "" for the whole repository
}

func (f *DocSourceForm) check() error {
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" || utf8.RuneCountInString(f.Name) > docSourceNameMax || strings.ContainsFunc(f.Name, unicode.IsControl) {
		return util.NewInvalidArgumentErrorf("give a name of at most %d characters", docSourceNameMax)
	}
	parse := source.ParseAddress
	if f.Kind == source.KindGit {
		parse = source.ParseGitAddress
	}
	u, err := parse(f.Address)
	if err != nil {
		return util.NewInvalidArgumentErrorf("%s", err.Error())
	}
	f.Address = u.String()
	if f.Kind != source.KindGit {
		f.Branch, f.Folder = "", ""
	}
	switch f.Kind {
	case "":
		f.Kind = source.KindWebsite
	case source.KindWebsite:
		if f.Login != nil && f.Login.Kind == source.LoginToken {
			return util.NewInvalidArgumentErrorf("a website's login is HTTP Basic or one header")
		}
	case source.KindGit:
		if f.Branch, err = source.CheckBranch(f.Branch); err != nil {
			return util.NewInvalidArgumentErrorf("%s", err.Error())
		}
		if f.Folder, err = source.CleanFolder(f.Folder); err != nil {
			return util.NewInvalidArgumentErrorf("%s", err.Error())
		}
		if f.Login != nil && f.Login.Kind != "" && f.Login.Kind != source.LoginToken {
			return util.NewInvalidArgumentErrorf("a git repository takes a token")
		}
	case source.KindKiwix:
		if f.Login != nil && f.Login.Kind != "" {
			return util.NewInvalidArgumentErrorf("a Kiwix library takes no login")
		}
		f.Login, f.PageCap, f.Refresh = nil, 0, anorak_model.DocSourceRefreshDaily
		return nil
	default:
		return util.NewInvalidArgumentErrorf("a source is a website, a Kiwix library or a git repository")
	}
	if f.Login != nil && f.Login.Kind != "" {
		if err := f.Login.Check(); err != nil {
			return util.NewInvalidArgumentErrorf("%s", err.Error())
		}
	}
	most := setting.AnorakDocs.MaxSourcePages
	if f.PageCap == 0 {
		f.PageCap = min(DocSourcePageCap, most)
	}
	if f.PageCap < 1 || f.PageCap > most {
		return util.NewInvalidArgumentErrorf("give a page cap from 1 to %d", most)
	}
	switch f.Refresh {
	case "":
		f.Refresh = anorak_model.DocSourceRefreshDaily
	case anorak_model.DocSourceRefreshDaily, anorak_model.DocSourceRefreshWeekly, anorak_model.DocSourceRefreshManual:
	default:
		return util.NewInvalidArgumentErrorf("refresh daily, weekly or only when asked")
	}
	return nil
}

func encryptDocSourceLogin(l *source.Login) (string, error) {
	data, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return secret.EncryptSecret(setting.SecretKey, string(data))
}

// decryptDocSourceLogin reads a saved login; callers check HasLogin first.
func decryptDocSourceLogin(s *anorak_model.DocSource) (*source.Login, error) {
	plain, err := secret.DecryptSecret(setting.SecretKey, s.LoginEnc)
	if err != nil {
		return nil, errors.New("the saved login can't be read: save it again")
	}
	l := &source.Login{}
	if err := json.Unmarshal([]byte(plain), l); err != nil {
		return nil, errors.New("the saved login can't be read: save it again")
	}
	return l, nil
}

// nextDocSourceFetch is when a source fetched (or tried) at from is due again; 0 for one fetched only when asked.
func nextDocSourceFetch(refresh string, from timeutil.TimeStamp) timeutil.TimeStamp {
	switch refresh {
	case anorak_model.DocSourceRefreshManual:
		return 0
	case anorak_model.DocSourceRefreshWeekly:
		return from.Add(7 * 24 * 60 * 60)
	}
	return from.Add(24 * 60 * 60)
}

// ListDocSources lists the person's sources by name.
func ListDocSources(ctx context.Context, doer *user_model.User) ([]*anorak_model.DocSource, error) {
	if !DocSourcesOn(doer) {
		return nil, nil
	}
	return anorak_model.ListDocSources(ctx, doer.ID)
}

// GetDocSource returns one of the person's sources, ErrDocSourceNotExist for any other ID.
func GetDocSource(ctx context.Context, doer *user_model.User, id int64) (*anorak_model.DocSource, error) {
	if !DocSourcesOn(doer) {
		return nil, ErrDocSourceNotExist
	}
	s, err := anorak_model.GetDocSource(ctx, doer.ID, id)
	if err == nil && s == nil {
		err = ErrDocSourceNotExist
	}
	return s, err
}

// CreateDocSource adds a source and queues its first fetch, which for a library reads its catalog.
func CreateDocSource(ctx context.Context, doer *user_model.User, form DocSourceForm) (*anorak_model.DocSource, error) {
	if !DocSourcesOn(doer) {
		return nil, ErrDocSourcesOff
	}
	if err := form.check(); err != nil {
		return nil, err
	}
	s := &anorak_model.DocSource{
		OwnerID: doer.ID, Name: form.Name, LowerName: strings.ToLower(form.Name), Kind: form.Kind,
		Address: form.Address, PageCap: form.PageCap, Refresh: form.Refresh, State: anorak_model.DocSourceNew, Gen: 1,
		NextFetchUnix: timeutil.TimeStampNow(), Branch: form.Branch, Folder: form.Folder,
	}
	if form.Login != nil && form.Login.Kind != "" {
		enc, err := encryptDocSourceLogin(form.Login)
		if err != nil {
			return nil, err
		}
		s.LoginKind, s.LoginEnc = form.Login.Kind, enc
	}
	err := globallock.LockAndDo(ctx, docSourceUserLimit+strconv.FormatInt(doer.ID, 10), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			if n, err := anorak_model.CountDocSources(ctx, doer.ID); err != nil {
				return err
			} else if n >= int64(setting.AnorakDocs.MaxSources) {
				return ErrDocSourceLimit
			}
			if same, err := anorak_model.GetDocSourceByName(ctx, doer.ID, s.LowerName); err != nil {
				return err
			} else if same != nil {
				return ErrDocSourceExists
			}
			return db.Insert(ctx, s)
		})
	})
	if err != nil {
		return nil, err
	}
	pushDocSource(s.ID)
	return s, nil
}

// UpdateDocSource changes a source, keeping its kind. A new address or login, or a git repository's new branch or
// folder, empties it and fetches it again.
func UpdateDocSource(ctx context.Context, doer *user_model.User, id int64, form DocSourceForm) (*anorak_model.DocSource, error) {
	if _, err := GetDocSource(ctx, doer, id); err != nil {
		return nil, err
	}
	if err := form.check(); err != nil {
		return nil, err
	}
	var saved *anorak_model.DocSource
	emptied := false
	err := globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(id), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			s, err := anorak_model.GetDocSource(ctx, doer.ID, id)
			if err != nil {
				return err
			} else if s == nil {
				return ErrDocSourceNotExist
			} else if s.Kind != form.Kind {
				return util.NewInvalidArgumentErrorf("a source keeps its kind: add a new source for another kind")
			}
			lower := strings.ToLower(form.Name)
			if same, err := anorak_model.GetDocSourceByName(ctx, doer.ID, lower); err != nil {
				return err
			} else if same != nil && same.ID != s.ID {
				return ErrDocSourceExists
			}
			cols := []string{"name", "lower_name", "page_cap", "refresh", "next_fetch_unix", "head_commit"}
			emptied = form.Address != s.Address || form.Login != nil || form.Branch != s.Branch || form.Folder != s.Folder
			if emptied || form.PageCap != s.PageCap {
				s.HeadCommit = "" // read the tree again, for the pages a new cap takes in or leaves out
			}
			if form.Login != nil {
				s.LoginKind, s.LoginEnc = "", ""
				if form.Login.Kind != "" {
					if s.LoginEnc, err = encryptDocSourceLogin(form.Login); err != nil {
						return err
					}
					s.LoginKind = form.Login.Kind
				}
			}
			s.Name, s.LowerName, s.PageCap, s.Refresh, s.Address = form.Name, lower, form.PageCap, form.Refresh, form.Address
			s.Branch, s.Folder = form.Branch, form.Folder
			switch {
			case emptied:
				s.Gen++
				s.State, s.Error, s.Pages, s.LastFetchedUnix, s.NextFetchUnix = anorak_model.DocSourceNew, "", 0, 0, timeutil.TimeStampNow()
				s.Catalog = ""
				cols = append(cols, "address", "login_kind", "login_enc", "gen", "state", "error", "pages", "last_fetched_unix", "catalog", "branch", "folder")
				if err := anorak_model.EmptyDocSourcePages(ctx, s.ID); err != nil {
					return err
				}
			case s.LastFetchedUnix == 0:
				s.NextFetchUnix = timeutil.TimeStampNow()
			default:
				s.NextFetchUnix = nextDocSourceFetch(s.Refresh, s.LastFetchedUnix)
			}
			if s.Refresh == anorak_model.DocSourceRefreshManual && !emptied {
				s.NextFetchUnix = 0
			}
			if _, err := anorak_model.UpdateDocSource(ctx, s, cols...); err != nil {
				return err
			}
			saved = s
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if emptied {
		if idx := docsIndex.Load(); idx != nil {
			if err := globallock.LockAndDo(ctx, saved.LockKey(), func(ctx context.Context) error {
				return (*idx).DeleteScope(ctx, docSourceScope(saved.ID))
			}); err != nil {
				log.Error("%s drive sources: drop the old pages of source %d: %v", logPrefix, saved.ID, err) // hits are checked against the pages, which are gone
			}
		}
		pushDocSource(saved.ID)
	}
	return saved, nil
}

// DeleteDocSource deletes a source, its links and its pages; its index entries go right after, or at the next pass.
func DeleteDocSource(ctx context.Context, doer *user_model.User, id int64) error {
	if _, err := GetDocSource(ctx, doer, id); err != nil {
		return err
	}
	if err := globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(id), func(ctx context.Context) error {
		if s, err := anorak_model.GetDocSource(ctx, doer.ID, id); err != nil {
			return err
		} else if s == nil {
			return ErrDocSourceNotExist
		}
		return anorak_model.MarkDocSourceDeleted(ctx, id)
	}); err != nil {
		return err
	}
	if err := finishDeletedDocSource(ctx, id); err != nil && !errors.Is(err, ErrDocsSearchNotReady) {
		log.Error("%s drive sources: finish deleting source %d: %v", logPrefix, id, err) // the pass retries it
	}
	return nil
}

// TestDocSource checks that a source's address answers with its login: the form's, or with id the saved source's
// login when the form keeps it. A library's test reads its catalog.
func TestDocSource(ctx context.Context, doer *user_model.User, id int64, form DocSourceForm) (*source.TestResult, error) {
	if !DocSourcesOn(doer) {
		return nil, ErrDocSourcesOff
	}
	if err := form.check(); err != nil {
		return nil, err
	}
	login := form.Login
	if id != 0 {
		s, err := GetDocSource(ctx, doer, id)
		if err != nil {
			return nil, err
		}
		if login == nil && s.HasLogin() {
			if login, err = decryptDocSourceLogin(s); err != nil {
				return nil, util.NewInvalidArgumentErrorf("%s", err.Error())
			}
		}
	}
	if login != nil && login.Kind == "" {
		login = nil
	}
	if form.Kind == source.KindKiwix {
		k, err := source.NewKiwix(form.Address, docSourceClient())
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s", err.Error())
		}
		res, err := k.Test(ctx)
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s", cutDocSourceError(err.Error()))
		}
		return res, nil
	}
	var src source.Source
	var err error
	if form.Kind == source.KindGit {
		src, err = source.NewGit(form.Address, form.Branch, form.Folder, login, docsSourcesTempDir())
	} else {
		src, err = source.NewWebsite(form.Address, login, docSourceClient())
	}
	if err != nil {
		return nil, util.NewInvalidArgumentErrorf("%s", err.Error())
	}
	res, err := src.Test(ctx)
	if err != nil {
		return nil, util.NewInvalidArgumentErrorf("%s", cutDocSourceError(err.Error()))
	}
	return res, nil
}

// FetchDocSourceNow queues a fetch of the person's source; one running already isn't started twice.
func FetchDocSourceNow(ctx context.Context, doer *user_model.User, id int64) error {
	if _, err := GetDocSource(ctx, doer, id); err != nil {
		return err
	}
	pushDocSource(id)
	return nil
}

func isRepoAdmin(ctx context.Context, repo *repo_model.Repository, u *user_model.User) (bool, error) {
	if u == nil {
		return false, nil
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, u)
	if err != nil {
		return false, err
	}
	return perm.IsAdmin(), nil
}

// LinkDocSource links one of the doer's sources to a repo they administer, so its Drive search covers it.
func LinkDocSource(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, id int64) error {
	if !DocSourcesOn(doer) {
		return ErrDocSourcesOff
	}
	if admin, err := isRepoAdmin(ctx, repo, doer); err != nil {
		return err
	} else if !admin {
		return ErrDocSourcePermission
	}
	return globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(id), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			if s, err := anorak_model.GetDocSource(ctx, doer.ID, id); err != nil {
				return err
			} else if s == nil {
				return ErrDocSourceNotExist
			}
			if l, err := anorak_model.GetDocSourceRepo(ctx, id, repo.ID); err != nil || l != nil {
				return err
			}
			return db.Insert(ctx, &anorak_model.DocSourceRepo{SourceID: id, RepoID: repo.ID, LinkerID: doer.ID})
		})
	})
}

// UnlinkDocSource takes a source out of a repo's search at once; any admin of the repo may.
func UnlinkDocSource(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, id int64) error {
	if admin, err := isRepoAdmin(ctx, repo, doer); err != nil {
		return err
	} else if !admin {
		return ErrDocSourcePermission
	}
	removed, err := anorak_model.DeleteDocSourceRepo(ctx, id, repo.ID)
	if err == nil && !removed {
		err = ErrDocSourceNotExist
	}
	return err
}

// DocSourceLinkLive is the one rule for whether a linked source is searched in the repo: while outside sources are
// on and its owner is still an admin of the repo. Otherwise the link is paused, and comes back by itself.
func DocSourceLinkLive(ctx context.Context, s *anorak_model.DocSource, repo *repo_model.Repository) (bool, error) {
	if s == nil || s.OwnerID <= 0 || !setting.AnorakDocs.OutsideSourcesOn() {
		return false, nil
	}
	owner, err := user_model.GetUserByID(ctx, s.OwnerID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !DocSourcesOn(owner) {
		return false, nil
	}
	return isRepoAdmin(ctx, repo, owner)
}

// RepoDocSource is a source linked to a repo, as its settings list it. Paused links (not Live) aren't searched.
type RepoDocSource struct {
	Source *anorak_model.DocSource
	Owner  *user_model.User
	Link   *anorak_model.DocSourceRepo
	Live   bool
}

// ListRepoDocSources lists the sources linked to a repo, live or paused.
func ListRepoDocSources(ctx context.Context, repo *repo_model.Repository) ([]*RepoDocSource, error) {
	links, err := anorak_model.ListDocSourceReposByRepo(ctx, repo.ID)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	ids := make([]int64, len(links))
	for i, l := range links {
		ids[i] = l.SourceID
	}
	sources, err := anorak_model.GetDocSourcesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	list := make([]*RepoDocSource, 0, len(links))
	for _, l := range links {
		s := sources[l.SourceID]
		if s == nil {
			continue
		}
		live, err := DocSourceLinkLive(ctx, s, repo)
		if err != nil {
			return nil, err
		}
		owner, err := user_model.GetUserByID(ctx, s.OwnerID)
		if err != nil && !user_model.IsErrUserNotExist(err) {
			return nil, err
		}
		list = append(list, &RepoDocSource{Source: s, Owner: owner, Link: l, Live: live})
	}
	return list, nil
}

// DocSourceRepoLink is a repo one of the person's sources is linked to, as the source's page lists it.
type DocSourceRepoLink struct {
	Repo *repo_model.Repository
	Live bool
}

// ListDocSourceLinks lists the repos the person's source is linked to.
func ListDocSourceLinks(ctx context.Context, doer *user_model.User, id int64) ([]*DocSourceRepoLink, error) {
	s, err := GetDocSource(ctx, doer, id)
	if err != nil {
		return nil, err
	}
	links, err := anorak_model.ListDocSourceReposBySource(ctx, id)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	ids := make([]int64, len(links))
	for i, l := range links {
		ids[i] = l.RepoID
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	list := make([]*DocSourceRepoLink, 0, len(links))
	for _, l := range links {
		if r := repos[l.RepoID]; r != nil {
			live, err := DocSourceLinkLive(ctx, s, r)
			if err != nil {
				return nil, err
			}
			list = append(list, &DocSourceRepoLink{Repo: r, Live: live})
		}
	}
	return list, nil
}

// ListDocSourcePages lists a page (from 1) of the person's source's pages by path, filtered by path or title.
func ListDocSourcePages(ctx context.Context, doer *user_model.User, id int64, filter string, page, pageSize int) ([]*anorak_model.DocSourcePage, int64, error) {
	if _, err := GetDocSource(ctx, doer, id); err != nil {
		return nil, 0, err
	}
	return anorak_model.ListDocSourcePages(ctx, anorak_model.ListDocSourcePagesOptions{
		SourceID: id, Filter: strings.TrimSpace(filter), ListOptions: db.ListOptions{Page: max(page, 1), PageSize: pageSize},
	})
}

// DriveSources lists the sources a Drive's search covers: a repo's live links, or a person's own sources, by name.
func DriveSources(ctx context.Context, d Drive) ([]*anorak_model.DocSource, error) {
	if !setting.AnorakDocs.OutsideSourcesOn() {
		return nil, nil
	}
	if d.Person != nil {
		return ListDocSources(ctx, d.Person)
	}
	linked, err := ListRepoDocSources(ctx, d.Repo)
	if err != nil {
		return nil, err
	}
	var list []*anorak_model.DocSource
	for _, l := range linked {
		if l.Live {
			list = append(list, l.Source)
		}
	}
	return list, nil
}

// driveSource returns a source the Drive's search covers, ErrDocSourceNotExist for any other.
func driveSource(ctx context.Context, d Drive, id int64) (*anorak_model.DocSource, error) {
	if d.Person != nil {
		return GetDocSource(ctx, d.Person, id)
	}
	if !setting.AnorakDocs.OutsideSourcesOn() {
		return nil, ErrDocSourceNotExist
	}
	link, err := anorak_model.GetDocSourceRepo(ctx, id, d.Repo.ID)
	if err != nil {
		return nil, err
	} else if link == nil {
		return nil, ErrDocSourceNotExist
	}
	s, err := anorak_model.GetDocSourceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if live, err := DocSourceLinkLive(ctx, s, d.Repo); err != nil {
		return nil, err
	} else if !live {
		return nil, ErrDocSourceNotExist
	}
	return s, nil
}

// GetDriveSourcePage returns a source page and its text for the fetched-text page: of a source the Drive's search
// covers (callers check CanReadDocs for a repo's), ErrDocSourceNotExist otherwise.
func GetDriveSourcePage(ctx context.Context, d Drive, sourceID, pageID int64) (*anorak_model.DocSource, *anorak_model.DocSourcePage, []*anorak_model.DocSourcePart, error) {
	s, err := driveSource(ctx, d, sourceID)
	if err != nil {
		return nil, nil, nil, err
	}
	p, err := anorak_model.GetDocSourcePage(ctx, s.ID, pageID)
	if err != nil {
		return nil, nil, nil, err
	} else if p == nil {
		return nil, nil, nil, ErrDocSourceNotExist
	}
	parts, err := anorak_model.GetDocSourceParts(ctx, p.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := driveSource(ctx, d, sourceID); err != nil { // unlinked or deleted while it was read
		return nil, nil, nil, err
	}
	return s, p, parts, nil
}

func cutDocSourceError(s string) string {
	if len(s) <= docSourceErrorMax {
		return s
	}
	cut := docSourceErrorMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
