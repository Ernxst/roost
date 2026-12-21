package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"roost/internal/export"
	"roost/internal/links"
	"roost/internal/meaning"
	"roost/internal/media"
	"roost/internal/store"
	"roost/internal/xparse"
	"roost/internal/xsync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

// SyncProgress reports each stage of a sync to the page.
var SyncProgress = mygo.NewEvent[xsync.Progress]("syncProgress")

// BackupFinished reports each backup, so the page can show one that failed.
var BackupFinished = mygo.NewEvent[store.Backup]("backupFinished")

// ThreadsFound reports how many threads a background pass found, so the page
// can show them.
var ThreadsFound = mygo.NewEvent[int]("threadsFound")

// Library is the bookmark library as the frontend sees it.
type Library struct {
	mu      sync.Mutex
	lib     *store.Store
	main    *mygo.Window
	syncing bool
	media   *media.Cache
	caching sync.Mutex
	// threading serialises thread capture, which shares one hidden page.
	threading sync.Mutex
	linking   sync.Mutex
	// meaning is the sentence embedding for suggestions, or nil when this
	// Mac has none.
	meaning   *meaning.Model
	embedding sync.Mutex
	tray      *menuBar
}

func (l *Library) store() (*store.Store, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lib == nil {
		return nil, errors.New("the library is still opening")
	}
	return l.lib, nil
}

// List returns the bookmarks matching the query, newest bookmark first.
func (l *Library) List(q store.Query) (store.ListResult, error) {
	s, err := l.store()
	if err != nil {
		return store.ListResult{}, err
	}
	return s.List(q)
}

// Stats counts bookmarks and describes the last sync.
func (l *Library) Stats() (store.Stats, error) {
	s, err := l.store()
	if err != nil {
		return store.Stats{}, err
	}
	return s.Stats()
}

// Collections lists the user's collections with their bookmark counts.
func (l *Library) Collections() ([]store.Collection, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Collections()
}

// Authors lists the authors the user has bookmarked most, every one of them
// if limit is negative.
func (l *Library) Authors(limit int) ([]store.Author, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Authors(limit)
}

// AuthorSummary describes what the library holds by one author.
func (l *Library) AuthorSummary(handle string) (store.AuthorSummary, error) {
	s, err := l.store()
	if err != nil {
		return store.AuthorSummary{}, err
	}
	return s.AuthorSummary(handle)
}

// CreateCollection makes a collection; a non-empty query makes it a smart
// collection that holds whatever matches that search.
func (l *Library) CreateCollection(name string, hue int, query string) (store.Collection, error) {
	s, err := l.store()
	if err != nil {
		return store.Collection{}, err
	}
	return s.CreateCollection(name, hue, query, time.Now())
}

func (l *Library) UpdateCollection(id int64, name string, hue int, query string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.UpdateCollection(id, name, hue, query)
}

func (l *Library) DeleteCollection(id int64) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.DeleteCollection(id)
}

// SetInCollection adds a bookmark to a collection or takes it out.
func (l *Library) SetInCollection(tweetID string, collectionID int64, in bool) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.SetInCollection(tweetID, collectionID, in, time.Now())
}

func (l *Library) SetNote(tweetID, note string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.SetNote(tweetID, note)
}

// MarkOpened records that the user opened a bookmark in roost.
func (l *Library) MarkOpened(tweetID string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.MarkOpened(tweetID, time.Now())
}

// SetAside takes a bookmark out of the sorting queue without filing it, or
// puts it back.
func (l *Library) SetAside(tweetID string, aside bool) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.SetAside(tweetID, aside, time.Now())
}

// Revisit picks bookmarks worth seeing again: posts from this day in
// earlier years, never-opened ones and a random handful.
func (l *Library) Revisit(n int) (store.Revisit, error) {
	s, err := l.store()
	if err != nil {
		return store.Revisit{}, err
	}
	return s.Revisit(time.Now(), n)
}

// Settings returns the user's preferences.
func (l *Library) Settings() (store.Settings, error) {
	s, err := l.store()
	if err != nil {
		return store.Settings{}, err
	}
	return s.Settings()
}

func (l *Library) SaveSettings(v store.Settings) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	if err := s.SaveSettings(v); err != nil {
		return err
	}
	go l.cacheMedia()
	return nil
}

// MediaUsage is how much media is kept on disk.
type MediaUsage struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

func (l *Library) MediaUsage() (MediaUsage, error) {
	files, bytes, err := l.media.Usage()
	return MediaUsage{files, bytes}, err
}

// cacheMedia downloads any media in the library not yet on disk. One run
// happens at a time; a call during a run waits, then fetches whatever is
// still missing.
func (l *Library) cacheMedia() {
	l.caching.Lock()
	defer l.caching.Unlock()
	s, err := l.store()
	if err != nil {
		return
	}
	settings, err := s.Settings()
	if err != nil {
		log.Printf("media: %v", err)
		return
	}
	urls, err := s.MediaURLs(settings.CacheVideos)
	if err != nil {
		log.Printf("media: %v", err)
		return
	}
	if n := l.media.Prefetch(context.Background(), urls); n > 0 {
		log.Printf("media: kept %d new files", n)
	}
}

// Thread returns the posts in a bookmark's thread, in reading order, or
// none if it stands alone or has not been checked.
func (l *Library) Thread(tweetID string) ([]xparse.Tweet, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Thread(tweetID)
}

// LoadThread reads a bookmark's thread from X now and returns it.
func (l *Library) LoadThread(tweetID, url string) ([]xparse.Tweet, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	l.threading.Lock()
	defer l.threading.Unlock()
	page := openSyncPage(l.main, "about:blank")
	defer page.Close()
	d, err := xsync.Open(context.Background(), page, store.DetailCandidate{ID: tweetID, URL: url}, 0)
	if err != nil {
		return nil, err
	}
	if err := s.SaveThread(tweetID, d.Thread, time.Now()); err != nil {
		return nil, err
	}
	if d.Post.Article != nil {
		if err := s.SaveArticle(d.Post, time.Now()); err != nil {
			return nil, err
		}
	}
	if d.Thread == nil {
		return []xparse.Tweet{}, nil
	}
	return d.Thread, nil
}

// openPosts opens bookmarks on X one at a time, keeping the threads they
// belong to and the articles they publish. It works through a batch at a
// gentle pace. It stops if X is signed out, or if X sends nothing for three
// posts in a row, which suggests X is limiting requests.
func (l *Library) openPosts() {
	s, err := l.store()
	if err != nil {
		return
	}
	l.threading.Lock()
	defer l.threading.Unlock()
	cands, err := s.DetailCandidates(200)
	if err != nil || len(cands) == 0 {
		return
	}
	page := openSyncPage(l.main, "about:blank")
	defer page.Close()
	opened, threads, articles, empty := 0, 0, 0, 0
	for _, c := range cands {
		d, err := xsync.Open(context.Background(), page, c, 0)
		if errors.Is(err, xsync.ErrSignedOut) {
			log.Printf("posts: X is signed out; stopping")
			break
		}
		if errors.Is(err, xsync.ErrNothing) {
			if empty++; empty == 3 {
				log.Printf("posts: X sent nothing for 3 posts in a row; stopping")
				break
			}
			continue
		}
		empty = 0
		if err != nil {
			log.Printf("posts: %s: %v", c.ID, err)
			continue
		}
		opened++
		if err := s.SaveThread(c.ID, d.Thread, time.Now()); err != nil {
			log.Printf("posts: %v", err)
			return
		}
		if d.Thread != nil {
			threads++
		}
		if c.Article != "" && d.Post.Article != nil {
			if err := s.SaveArticle(d.Post, time.Now()); err != nil {
				log.Printf("posts: %v", err)
				return
			}
			articles++
		}
		time.Sleep(1500 * time.Millisecond)
	}
	log.Printf("posts: opened %d of %d, found %d threads and %d articles", opened, len(cands), threads, articles)
	if threads > 0 {
		ThreadsFound.Broadcast(threads)
		go l.cacheMedia()
	}
}

// Links returns the links in a post and what roost saved of each page.
func (l *Library) Links(tweetID string) ([]store.SavedLink, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Links(tweetID)
}

// Page returns the saved copy of a linked page, text included.
func (l *Library) Page(url string) (*links.Page, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Page(url)
}

// saveLinks fetches the pages bookmarks link to and keeps their text. One
// run happens at a time.
func (l *Library) saveLinks() {
	s, err := l.store()
	if err != nil {
		return
	}
	l.linking.Lock()
	defer l.linking.Unlock()
	urls, err := s.LinkCandidates(500)
	if err != nil || len(urls) == 0 {
		return
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range jobs {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				page := links.Fetch(ctx, u)
				cancel()
				if err := s.SaveLink(page, time.Now()); err != nil {
					log.Printf("links: %v", err)
				}
			}
		}()
	}
	for _, u := range urls {
		jobs <- u
	}
	close(jobs)
	wg.Wait()
	log.Printf("links: saved %d pages", len(urls))
}

// embedPosts gives every current bookmark a sentence vector, so suggestions
// can weigh what posts mean. One run happens at a time.
func (l *Library) embedPosts() {
	if l.meaning == nil {
		return
	}
	s, err := l.store()
	if err != nil {
		return
	}
	l.embedding.Lock()
	defer l.embedding.Unlock()
	if err := s.DropNonEnglishVectors(); err != nil {
		log.Printf("meaning: %v", err)
		return
	}
	model := l.meaning.Name()
	total := 0
	for {
		posts, err := s.VectorCandidates(model, 200)
		if err != nil {
			log.Printf("meaning: %v", err)
			return
		}
		if len(posts) == 0 {
			break
		}
		vectors := make(map[string][]float32, len(posts))
		for _, p := range posts {
			v, ok := l.meaning.Vector(p.Text)
			if !ok {
				v = nil
			}
			vectors[p.ID] = v
		}
		if err := s.SaveVectors(model, vectors); err != nil {
			log.Printf("meaning: %v", err)
			return
		}
		total += len(posts)
	}
	if total > 0 {
		log.Printf("meaning: embedded %d posts", total)
	}
}

// AddHighlight keeps a passage from a post, or from a page it links to when
// source is that page's URL.
func (l *Library) AddHighlight(tweetID, source, quote string) (store.Highlight, error) {
	s, err := l.store()
	if err != nil {
		return store.Highlight{}, err
	}
	return s.AddHighlight(tweetID, source, quote, time.Now())
}

func (l *Library) RestoreHighlight(id int64, tweetID, source, quote, note, createdAt string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return fmt.Errorf("parse highlight creation time: %w", err)
	}
	return s.RestoreHighlight(store.Highlight{
		ID: id, TweetID: tweetID, Source: source, Quote: quote, Note: note, CreatedAt: at,
	})
}

func (l *Library) DeleteHighlight(id int64) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.DeleteHighlight(id)
}

// SetHighlightNote keeps what the user wrote about a highlighted passage.
func (l *Library) SetHighlightNote(id int64, note string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.SetHighlightNote(id, note)
}

func (l *Library) Highlights(tweetID string) ([]store.Highlight, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Highlights(tweetID)
}

// Suggest ranks the collections a post might belong in.
func (l *Library) Suggest(tweetID string) ([]store.Suggestion, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Suggest(tweetID, 3)
}

// Export writes the library as Markdown notes. With choose set, or before
// the first export, it asks for a folder; otherwise it writes to the folder
// used last time.
func (l *Library) Export(choose bool) (export.Result, error) {
	s, err := l.store()
	if err != nil {
		return export.Result{}, err
	}
	settings, err := s.Settings()
	if err != nil {
		return export.Result{}, err
	}
	dir := settings.ExportDir
	if choose || dir == "" {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            l.main,
			Title:             "Export to Markdown",
			Message:           "Choose a folder, such as an Obsidian vault. roost writes its notes into a roost folder inside it.",
			ButtonLabel:       "Export",
			Directory:         true,
			CreateDirectories: true,
			DefaultPath:       dir,
		})
		if err != nil || len(paths) == 0 {
			return export.Result{}, err
		}
		dir = paths[0]
	}
	res, err := export.Write(dir, s, l.media.Cached)
	if err != nil {
		return res, err
	}
	settings.ExportDir = dir
	return res, s.SaveSettings(settings)
}

// ChooseBackupDir asks for a folder to back the library up to after each
// sync, saves it and backs up straight away. It returns the folder, or ""
// when cancelled.
func (l *Library) ChooseBackupDir() (string, error) {
	s, err := l.store()
	if err != nil {
		return "", err
	}
	settings, err := s.Settings()
	if err != nil {
		return "", err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:            l.main,
		Title:             "Back up the library",
		Message:           "Choose a folder, such as one in iCloud Drive. roost saves a copy of its library there after each sync.",
		ButtonLabel:       "Back Up",
		Directory:         true,
		CreateDirectories: true,
		DefaultPath:       settings.BackupDir,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	settings.BackupDir = paths[0]
	if err := s.SaveSettings(settings); err != nil {
		return "", err
	}
	return settings.BackupDir, l.backUp(s)
}

// BackUp copies the library into the backup folder now.
func (l *Library) BackUp() error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return l.backUp(s)
}

// backUp copies the library into the user's backup folder, if they chose
// one, drops the oldest copies there and records how it went.
func (l *Library) backUp(s *store.Store) error {
	settings, err := s.Settings()
	if err != nil || settings.BackupDir == "" {
		return err
	}
	b := store.Backup{Dir: settings.BackupDir}
	_, err = s.Backup(b.Dir, time.Now())
	if err == nil {
		err = store.PruneBackups(b.Dir)
	}
	if err != nil {
		err = fmt.Errorf("back up the library: %w", err)
		b.Error = err.Error()
	}
	b.FinishedAt = time.Now()
	if rerr := s.RecordBackup(b); rerr != nil {
		return errors.Join(err, rerr)
	}
	BackupFinished.Broadcast(b)
	return err
}

// ShareCollection asks where to save one collection as a Markdown file and
// optionally includes its private notes. It returns the file's path, or "" when
// cancelled.
func (l *Library) ShareCollection(id int64, includeNotes bool) (string, error) {
	s, err := l.store()
	if err != nil {
		return "", err
	}
	cols, err := s.Collections()
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(cols, func(c store.Collection) bool { return c.ID == id })
	if i < 0 {
		return "", fmt.Errorf("no collection %d", id)
	}
	c := cols[i]
	res, err := s.List(store.Query{Collection: id, Limit: math.MaxInt32})
	if err != nil {
		return "", err
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent:      l.main,
		Title:       "Share " + c.Name,
		ButtonLabel: "Save",
		DefaultPath: strings.ReplaceAll(c.Name, "/", "-") + ".md",
		Filters:     []mygo.FileFilter{{Name: "Markdown", Extensions: []string{"md"}}},
	})
	if err != nil || path == "" {
		return "", err
	}
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	if err := export.Collection(f, c, res.Items, s.Highlights, includeNotes); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

// Reveal shows a file or folder in Finder.
func (l *Library) Reveal(path string) { mygo.Shell.ShowItemInFolder(path) }

// Get returns one bookmark.
func (l *Library) Get(tweetID string) (store.Bookmark, error) {
	s, err := l.store()
	if err != nil {
		return store.Bookmark{}, err
	}
	return s.Get(tweetID)
}

// AllHighlights lists every highlight with its post, newest first.
func (l *Library) AllHighlights() ([]store.Highlight, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.AllHighlights()
}

//go:embed CHANGELOG.md
var changelog string

// About is roost's version and the changelog of every version so far.
type About struct {
	Version string `json:"version"`
	// Changelog is CHANGELOG.md, in Markdown.
	Changelog string `json:"changelog"`
}

func (l *Library) About() About {
	return About{Version: mygo.App.Version(), Changelog: changelog}
}

// Wall returns every bookmark with photos, videos or GIFs.
func (l *Library) Wall() ([]store.Bookmark, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.Wall()
}

// Duplicates returns the sets of bookmarks that share a post, a link or an
// image.
func (l *Library) Duplicates() ([]store.Duplicates, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.FindDuplicates()
}

// Sync starts bringing the library up to date with X and returns at once;
// SyncProgress reports how it goes. A full sync reads every bookmark and
// records bookmarks that are missing after the complete scan.
func (l *Library) Sync(full bool) error { return l.startSync(full, false) }

// startSync reads X's bookmarks in the background. A background sync tells
// the user about new bookmarks with a notification.
func (l *Library) startSync(full, background bool) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	l.mu.Lock()
	if l.syncing {
		l.mu.Unlock()
		return errors.New("a sync is already running")
	}
	l.syncing = true
	l.mu.Unlock()
	l.trayChanged()

	go func() {
		defer func() {
			l.mu.Lock()
			l.syncing = false
			l.mu.Unlock()
			l.trayChanged()
		}()
		page := openSyncPage(l.main, xsync.BookmarksURL)
		defer page.Close()
		var p xsync.Page = page
		var loginTimeout time.Duration
		if background {
			// Nobody asked for this sync, so it gives up rather than show
			// X's sign-in page.
			p, loginTimeout = quietPage{page}, time.Nanosecond
		}
		rec, err := xsync.Run(context.Background(), p, s, xsync.Options{
			Full:         full,
			Background:   background,
			LoginTimeout: loginTimeout,
			Progress: func(p xsync.Progress) {
				log.Printf("sync: %s, %d seen, %d new, %d removed %s", p.Phase, p.Seen, p.Added, p.Removed, p.Message)
				SyncProgress.Broadcast(p)
			},
		})
		if err != nil {
			log.Printf("sync: %v", err)
		} else {
			if err := l.backUp(s); err != nil {
				log.Printf("backup: %v", err)
			}
			if background {
				l.notifySync(s, rec)
			}
		}
		go l.openPosts()
		go func() {
			l.saveLinks()
			l.embedPosts()
		}()
		l.cacheMedia()
	}()
	return nil
}

// Import adds bookmarks from a file of X's raw Bookmarks responses, a JSON
// array of response bodies, and returns how many were new.
func (l *Library) Import() (int, error) {
	s, err := l.store()
	if err != nil {
		return 0, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:  l.main,
		Title:   "Import bookmarks",
		Message: "Choose a file of raw X Bookmarks responses (raw-graphql-responses.json).",
		Filters: []mygo.FileFilter{{Name: "JSON", Extensions: []string{"json"}}},
	})
	if err != nil || len(paths) == 0 {
		return 0, err
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		return 0, err
	}
	var bodies []json.RawMessage
	if err := json.Unmarshal(data, &bodies); err != nil {
		return 0, fmt.Errorf("%s is not a JSON array of responses: %w", filepath.Base(paths[0]), err)
	}
	now := time.Now()
	added := 0
	for _, body := range bodies {
		entries, err := xparse.Parse(body)
		if err != nil {
			return added, err
		}
		n, err := s.Ingest(entries, now)
		if err != nil {
			return added, err
		}
		added += n
	}
	return added, nil
}

// Open opens a URL in the default browser.
func (l *Library) Open(url string) error { return mygo.Shell.OpenExternal(url) }

func main() {
	library := &Library{}
	mygo.Bind(library)
	mygo.Use(updater.Plugin)

	mygo.App.WhenReady(func() {
		dir, err := mygo.App.Path(mygo.PathUserData)
		if err == nil {
			err = os.MkdirAll(dir, 0o755)
		}
		var lib *store.Store
		if err == nil {
			lib, err = store.Open(filepath.Join(dir, "library.db"))
		}
		if err != nil {
			log.Fatalf("open library: %v", err)
		}
		library.mu.Lock()
		library.lib = lib
		library.mu.Unlock()
		library.media = media.New(filepath.Join(dir, "media"))
		if err := mygo.Protocol.Handle(media.Scheme, library.media); err != nil {
			log.Fatalf("media: %v", err)
		}
		if m, err := meaning.New(); err != nil {
			log.Printf("meaning: %v; suggestions use words alone", err)
		} else {
			library.meaning = m
		}
		go library.cacheMedia()
		go library.openPosts()
		go func() {
			library.saveLinks()
			library.embedPosts()
		}()
		go library.schedule()
		library.main = mygo.NewWindow(mygo.WindowOptions{
			Title:           "roost",
			Width:           1240,
			Height:          820,
			MinWidth:        760,
			MinHeight:       520,
			TitleBarStyle:   mygo.TitleBarHiddenInset,
			BackgroundColor: "light-dark(#efe9dc, #15130f)", // --paper in src/style.css
			Transparent:     true,
			Vibrancy:        mygo.VibrancySidebar, // shows through the rail
			StateKey:        "main",
			URL:             "/",
		})
		library.stayInMenuBar()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
