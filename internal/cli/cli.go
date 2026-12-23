// Package cli runs noteapp's commands, with which scripts and AI agents work
// with the notes without the interface.
package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
	"github.com/sagarthakore/noteapp/internal/syncer"
)

const (
	// syncWait is how long a command waits for the server.
	syncWait = 30 * time.Second
	// fresh is how old the local copy may be before a command updates it.
	fresh = time.Minute
)

// Request is a command to run.
type Request struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin,omitempty"`
}

// Response is what a command printed.
type Response struct {
	Out      string   `json:"out,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Err      string   `json:"err,omitempty"`
}

// Backend is what commands work on.
type Backend struct {
	Store *store.Store
	Sync  func(context.Context, syncer.Progress) (syncer.Result, error)
	// Live means the app is open, and downloads changes by itself.
	Live bool
}

// options are the flags of all commands; each command defines some of them.
type options struct {
	json, trash, todo, done                bool
	limit                                  int
	title, notebook                        string
	body, version, appended, replace, with string
	tags, untags                           []string
	set                                    map[string]bool // flags that were given
}

type command struct {
	name, args, summary string
	min, max            int // number of arguments; max -1 is any
	flags               func(*flag.FlagSet, *options)
	check               func(*options) error
	writes              bool
	run                 func(*run) error
}

// run is a command being carried out.
type run struct {
	options
	args []string
	st   *store.Store
	out  bytes.Buffer
}

func list(to *[]string) func(string) error {
	return func(s string) error {
		if s = strings.TrimPrefix(oneLine(s), "#"); s == "" {
			return errors.New("the tag is empty")
		}
		*to = append(*to, s)
		return nil
	}
}

var commands = []*command{
	{
		name: "search", args: "[query]", summary: "list notes, last edited first; all of them without a query", max: -1, run: search,
		flags: func(fs *flag.FlagSet, o *options) {
			fs.IntVar(&o.limit, "limit", 50, "show at most `n` notes; 0 shows all")
			fs.BoolVar(&o.trash, "trash", false, "list the notes in the trash instead (takes no query)")
		},
	},
	{
		name: "read", args: "<note>", summary: "print a note", min: 1, max: 1, run: read,
	},
	{
		name: "notebooks", summary: "list the notebooks", run: notebooks,
	},
	{
		name: "tags", summary: "list the tags", run: tags,
	},
	{
		name: "create", summary: "add a note", writes: true, run: create,
		flags: func(fs *flag.FlagSet, o *options) {
			fs.StringVar(&o.title, "title", "", "`title` of the note (required)")
			fs.StringVar(&o.notebook, "notebook", "", "`notebook` to put it in (required)")
			fs.StringVar(&o.body, "body", "", "`text` of the note, in Markdown; - reads it from standard input")
			fs.Func("tag", "add this `tag`; can be repeated", list(&o.tags))
			fs.BoolVar(&o.todo, "todo", false, "make it a to-do")
		},
		check: func(o *options) error {
			if oneLine(o.title) == "" || o.notebook == "" {
				return errors.New("a new note needs -title and -notebook")
			}
			return nil
		},
	},
	{
		name: "edit", args: "<note>", summary: "change a note", min: 1, max: 1, writes: true, run: edit,
		flags: func(fs *flag.FlagSet, o *options) {
			fs.StringVar(&o.replace, "replace", "", "replace this `text`, which must occur exactly once, by the one in -with")
			fs.StringVar(&o.with, "with", "", "the new `text` for -replace; - reads it from standard input")
			fs.StringVar(&o.appended, "append", "", "add `text` on a new line at the end; - reads it from standard input")
			fs.StringVar(&o.body, "body", "", "replace the whole `text`; - reads it from standard input; needs -version")
			fs.StringVar(&o.version, "version", "", "the `version` that `noteapp read` showed; the edit is refused if the text changed since")
			fs.StringVar(&o.title, "title", "", "rename it to `title`")
			fs.StringVar(&o.notebook, "notebook", "", "move it to this `notebook`")
			fs.Func("tag", "add this `tag`; can be repeated", list(&o.tags))
			fs.Func("untag", "remove this `tag`; can be repeated", list(&o.untags))
			fs.BoolVar(&o.todo, "todo", false, "turn it into a to-do; -todo=false turns it into a note")
			fs.BoolVar(&o.done, "done", false, "tick a to-do; -done=false opens it again")
		},
		check: func(o *options) error {
			texts := 0
			for _, f := range []string{"replace", "append", "body"} {
				if o.set[f] {
					texts++
				}
			}
			switch {
			case len(o.set) == 0 || len(o.set) == 1 && (o.set["json"] || o.set["version"]):
				return errors.New("nothing to change")
			case texts > 1:
				return errors.New("use only one of -replace, -append and -body")
			case o.set["replace"] != o.set["with"]:
				return errors.New("-replace and -with go together")
			case o.set["replace"] && o.replace == "":
				return errors.New("-replace is empty")
			case o.set["body"] && o.version == "":
				return errors.New("-body replaces everything, so it needs the -version that `noteapp read` showed")
			case o.set["title"] && oneLine(o.title) == "":
				return errors.New("-title is empty")
			case o.set["done"] && o.set["todo"] && !o.todo:
				return errors.New("only a to-do can be done")
			}
			return nil
		},
	},
	{
		name: "trash", args: "<note>", summary: "move a note to the trash", min: 1, max: 1, writes: true, run: trash,
	},
	{
		name: "restore", args: "<note>", summary: "take a note out of the trash", min: 1, max: 1, writes: true, run: restore,
		flags: func(fs *flag.FlagSet, o *options) {
			fs.StringVar(&o.notebook, "notebook", "", "`notebook` to use if its own is gone")
		},
	},
}

// Overview describes all commands.
func Overview() string {
	var b strings.Builder
	b.WriteString("Commands, for scripts and AI agents:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-18s %s\n", strings.TrimSpace(c.name+" "+c.args), c.summary)
	}
	b.WriteString(`  help [command]     show this, or the flags of a command

<note> is an id, or a title that only one note has. A notebook is a name, a
path such as "Work/Projects", or an id. Every command takes -json.

A query takes words, '"a phrase"', -not, tag:name, notebook:name and type:todo.
Put -- before a query that starts with a dash.

Examples:
  noteapp search tag:docker backup
  noteapp read "Joplin backup"
  noteapp create -notebook Homelab -title "Router" -tag network -body "# Router"
  noteapp edit "Router" -replace "old words" -with "new words"
  noteapp edit "Router" -append - < more.md

Commands also work while noteapp is open, and changes show up there. They are
sent to the server right away, or later if it can't be reached. Nothing is
deleted for good: trashed notes can be restored.
`)
	return b.String()
}

func find(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

// parse reads the command line. A nil command means help holds the answer.
func parse(args []string) (c *command, o options, rest []string, help string, err error) {
	if args[0] == "help" {
		if len(args) == 1 {
			return nil, o, nil, Overview(), nil
		}
		args = []string{args[1], "-h"}
	}
	c = find(args[0])
	if c == nil {
		return nil, o, nil, "", fmt.Errorf("there is no command %q; see `noteapp help`", args[0])
	}
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.BoolVar(&o.json, "json", false, "print JSON")
	if c.flags != nil {
		c.flags(fs, &o)
	}
	wrong := func(err error) error { return fmt.Errorf("%w; see `noteapp help %s`", err, c.name) }
	// Flags may also come after the arguments, up to a "--".
	for left := args[1:]; len(left) > 0; {
		if err := fs.Parse(left); errors.Is(err, flag.ErrHelp) {
			var b strings.Builder
			fmt.Fprintf(&b, "noteapp %s: %s\n\n", strings.TrimSpace(c.name+" [flags] "+c.args), c.summary)
			fs.SetOutput(&b)
			fs.PrintDefaults()
			return nil, o, nil, b.String(), nil
		} else if err != nil {
			return nil, o, nil, "", wrong(err)
		}
		used := len(left) - fs.NArg()
		if used > 0 && left[used-1] == "--" {
			rest = append(rest, fs.Args()...)
			break
		}
		if left = fs.Args(); len(left) > 0 {
			rest, left = append(rest, left[0]), left[1:]
		}
	}
	o.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { o.set[f.Name] = true })
	switch {
	case len(rest) < c.min:
		return nil, o, nil, "", wrong(fmt.Errorf("%s needs %s", c.name, c.args))
	case c.max >= 0 && len(rest) > c.max:
		return nil, o, nil, "", wrong(fmt.Errorf("unexpected %q (put quotes around text with spaces)", rest[c.max]))
	}
	if c.check != nil {
		if err := c.check(&o); err != nil {
			return nil, o, nil, "", wrong(err)
		}
	}
	return c, o, rest, "", nil
}

// Prepare checks a command line and reads standard input if a flag asks for
// it. If the command only prints help, that is returned instead.
func Prepare(args []string, stdin io.Reader) (req Request, help string, err error) {
	c, o, _, help, err := parse(args)
	if err != nil || c == nil {
		return req, help, err
	}
	req.Args = args
	if o.body == "-" || o.with == "-" || o.appended == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return req, "", fmt.Errorf("reading standard input: %w", err)
		}
		// The last line end belongs to the shell, not to the text.
		req.Stdin = strings.TrimSuffix(lf(strings.TrimPrefix(string(data), "\ufeff")), "\n")
	}
	return req, "", nil
}

// Run carries out a command.
func Run(ctx context.Context, b Backend, req Request) (resp Response) {
	fail := func(err error) Response { resp.Err = err.Error(); return resp }
	if len(req.Args) == 0 {
		return fail(errors.New("no command"))
	}
	c, o, args, help, err := parse(req.Args)
	if err != nil {
		return fail(err)
	}
	if c == nil {
		return Response{Out: help}
	}
	for _, s := range []*string{&o.body, &o.with, &o.appended} {
		if *s == "-" {
			*s = req.Stdin
		}
		*s = lf(*s)
	}
	o.replace = lf(o.replace)

	if last := b.Store.State().LastSync; !b.Live && time.Since(last) > fresh {
		wait := syncWait
		if last.IsZero() {
			wait = time.Hour // everything has to be downloaded
		}
		res, err := b.sync(ctx, wait)
		switch {
		case err != nil && last.IsZero():
			return fail(fmt.Errorf("downloading the notes: %w", err))
		case err != nil:
			resp.warn("couldn't reach the server (%v); using the notes from %s", err, last.Format("2 Jan 15:04"))
		}
		resp.conflicts(res)
	} else if last.IsZero() {
		resp.warn("the first download hasn't finished; notes may be missing")
	}

	r := &run{options: o, args: args, st: b.Store}
	before := b.Store.Version()
	err = c.run(r)
	resp.Out = r.out.String()
	// Even when it failed: part of an edit may have been made.
	if c.writes && b.Store.Version() != before {
		res, err := b.sync(ctx, syncWait)
		if err != nil {
			resp.warn("saved on this computer, but not sent to the server yet: %v", err)
		}
		resp.conflicts(res)
	}
	if err != nil {
		return fail(err)
	}
	return resp
}

func (r *Response) warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func (r *Response) conflicts(res syncer.Result) {
	if res.Conflicts > 0 {
		r.warn("%d conflict(s): the text was also changed elsewhere. That version was kept, and the one from here is under Conflicts in noteapp", res.Conflicts)
	}
}

// sync exchanges changes with the server. It doesn't wait longer than asked
// for even if another sync is in the way.
func (b Backend) sync(ctx context.Context, wait time.Duration) (syncer.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	type result struct {
		res syncer.Result
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := b.Sync(ctx, nil)
		done <- result{res, err}
	}()
	select {
	case r := <-done:
		return r.res, r.err
	case <-ctx.Done():
		return syncer.Result{}, ctx.Err()
	}
}

// --- notes ---

type noteInfo struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Notebook string   `json:"notebook"`
	Tags     []string `json:"tags"`
	Todo     bool     `json:"todo"`
	Done     bool     `json:"done"`
	Updated  string   `json:"updated"`
	Trashed  bool     `json:"trashed,omitempty"`
	Conflict bool     `json:"conflict,omitempty"`
	// Format is that of the text: markdown, or html for most web clippings.
	Format string `json:"format,omitempty"`
	// Version identifies the text.
	Version string  `json:"version,omitempty"`
	Body    *string `json:"body,omitempty"`
}

func (r *run) info(n *joplin.Item) noteInfo {
	tags := r.st.TagsOf(n.ID())
	if tags == nil {
		tags = []string{}
	}
	return noteInfo{
		ID: n.ID(), Title: n.Title, Notebook: strings.Join(r.st.Path(n.ParentID()), "/"), Tags: tags,
		Todo: n.IsTodo(), Done: n.IsTodo() && n.Done(), Trashed: n.Deleted(), Conflict: n.IsConflict(),
		Updated: time.UnixMilli(n.UserUpdated()).Format(time.RFC3339),
	}
}

func (r *run) json(v any) error {
	e := json.NewEncoder(&r.out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// print writes text. Notes can come from web pages or other people, and
// escape sequences in them must not reach the terminal.
func (r *run) print(format string, args ...any) {
	r.out.WriteString(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			return -1
		}
		return c
	}, fmt.Sprintf(format, args...)))
}

// show prints a note: all of it, or only what describes it.
func (r *run) show(id string, body bool) error {
	n := r.st.Item(id)
	if n == nil {
		return errors.New("the note is gone")
	}
	i := r.info(n)
	text := lf(n.Body)
	i.Version, i.Format = version(text), "markdown"
	if n.Get("markup_language") == joplin.MarkupHTML {
		i.Format = "html"
	}
	if r.options.json {
		if body {
			i.Body = &text
		}
		return r.json(i)
	}
	r.print("id: %s\ntitle: %s\nnotebook: %s\n", i.ID, oneLine(i.Title), oneLine(i.Notebook))
	if len(i.Tags) > 0 {
		r.print("tags: %s\n", oneLine(strings.Join(i.Tags, ", ")))
	}
	if i.Todo {
		r.print("to-do: %s\n", map[bool]string{false: "open", true: "done"}[i.Done])
	}
	if i.Format != "markdown" {
		r.print("format: %s\n", i.Format)
	}
	if i.Trashed {
		r.print("in the trash: yes\n")
	}
	if i.Conflict {
		r.print("conflict copy: yes\n")
	}
	r.print("updated: %s\nversion: %s\n", i.Updated, i.Version)
	if body {
		r.print("\n%s\n", text)
	}
	return nil
}

func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func version(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:6])
}

// asID returns the id in s, which may be written as in a link between notes.
func asID(s string) string {
	s = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), ":/"))
	if joplin.ValidID(s) {
		return s
	}
	return ""
}

// note finds the note meant by ref: any by id, or by title one that is, or
// is not, in the trash.
func (r *run) note(ref string, trashed bool) (*joplin.Item, error) {
	if id := asID(ref); id != "" {
		if n := r.st.Item(id); n != nil && n.Type == joplin.TypeNote {
			return n, nil
		}
		return nil, fmt.Errorf("there is no note with the id %s", id)
	}
	notes := r.st.Notes()
	if trashed {
		notes = r.trashed()
	}
	var found []*joplin.Item
	for _, n := range notes {
		if strings.EqualFold(oneLine(n.Title), oneLine(ref)) {
			found = append(found, n)
		}
	}
	switch len(found) {
	case 0:
		where := ""
		if trashed {
			where = " in the trash"
		}
		return nil, fmt.Errorf("there is no note called %q%s; look for it with `noteapp search`", ref, where)
	case 1:
		return found[0], nil
	}
	return nil, ambiguous("notes", ref, found, r)
}

func ambiguous(what, ref string, found []*joplin.Item, r *run) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s are called %q; use the id:", len(found), what, ref)
	for _, it := range found {
		fmt.Fprintf(&b, "\n  %s  in %s", it.ID(), strings.Join(append([]string{"/"}, r.st.Path(it.ParentID())...), " "))
	}
	return errors.New(b.String())
}

// folder finds the notebook meant by ref: an id, a path or a name.
func (r *run) folder(ref string) (*joplin.Item, error) {
	id := asID(ref)
	var byName, byPath []*joplin.Item
	for _, f := range r.st.Tree("") {
		if f.ID() == id {
			return f.Item, nil
		}
		if strings.EqualFold(oneLine(f.Title), oneLine(ref)) {
			byName = append(byName, f.Item)
		}
		if strings.EqualFold(strings.Join(r.st.Path(f.ID()), "/"), strings.Trim(ref, "/ ")) {
			byPath = append(byPath, f.Item)
		}
	}
	switch {
	case len(byName) == 1:
		return byName[0], nil
	case len(byPath) == 1: // tells a top-level notebook from others of its name
		return byPath[0], nil
	case len(byName) > 1:
		return nil, ambiguous("notebooks", ref, byName, r)
	case len(byPath) > 1:
		return nil, ambiguous("notebooks", ref, byPath, r)
	}
	return nil, fmt.Errorf("there is no notebook %q; see `noteapp notebooks`", ref)
}

func (r *run) trashed() (out []*joplin.Item) {
	for _, it := range r.st.Trashed() {
		if it.Type == joplin.TypeNote {
			out = append(out, it)
		}
	}
	return out
}

func search(r *run) error {
	var notes []*joplin.Item
	query := strings.TrimSpace(strings.Join(r.args, " "))
	switch {
	case r.trash && query != "":
		return errors.New("-trash takes no query")
	case r.trash:
		notes = r.trashed()
	case query == "":
		notes = r.st.Notes()
	default:
		notes = r.st.Search(query)
	}
	total := len(notes)
	if r.limit > 0 && total > r.limit {
		notes = notes[:r.limit]
	}
	infos := []noteInfo{}
	for _, n := range notes {
		infos = append(infos, r.info(n))
	}
	if r.options.json {
		return r.json(map[string]any{"total": total, "notes": infos})
	}
	for _, i := range infos {
		mark := ""
		if i.Todo {
			mark = map[bool]string{false: "[ ] ", true: "[x] "}[i.Done]
		}
		title := oneLine(i.Title)
		if title == "" {
			title = "(untitled)"
		}
		line := fmt.Sprintf("%s  %s  %s%s  in %s", i.ID, i.Updated[:10], mark, title, oneLine(i.Notebook))
		for _, t := range i.Tags {
			line += " #" + oneLine(t)
		}
		r.print("%s\n", line)
	}
	switch {
	case total == 0:
		r.print("no notes found\n")
	case total > len(infos):
		r.print("(%d of %d notes; -limit shows more)\n", len(infos), total)
	}
	return nil
}

func read(r *run) error {
	n, err := r.note(r.args[0], false)
	if err != nil {
		return err
	}
	if n.Encrypted() {
		return errors.New("this note is encrypted, which noteapp can't read")
	}
	return r.show(n.ID(), true)
}

func notebooks(r *run) error {
	type info struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		Notes int    `json:"notes"`
	}
	out := []info{}
	for _, f := range r.st.Tree("") {
		out = append(out, info{f.ID(), strings.Join(r.st.Path(f.ID()), "/"), f.Notes})
	}
	if r.options.json {
		return r.json(out)
	}
	for _, f := range out {
		r.print("%s  %s (%d)\n", f.ID, oneLine(f.Path), f.Notes)
	}
	return nil
}

func tags(r *run) error {
	type info struct {
		Tag   string `json:"tag"`
		Notes int    `json:"notes"`
	}
	out := []info{}
	for _, t := range r.st.Tags() {
		out = append(out, info{t.Title, t.Notes})
	}
	if r.options.json {
		return r.json(out)
	}
	for _, t := range out {
		r.print("%s (%d)\n", oneLine(t.Tag), t.Notes)
	}
	return nil
}

func create(r *run) error {
	f, err := r.folder(r.notebook)
	if err != nil {
		return err
	}
	n, err := r.st.CreateNote(f.ID(), r.title, r.body, r.todo)
	if err != nil {
		return err
	}
	if len(r.tags) > 0 {
		if err := r.st.SetTags(n.ID(), r.tags); err != nil {
			return fmt.Errorf("the note was created as %s, but not tagged: %w", n.ID(), err)
		}
	}
	return r.show(n.ID(), false)
}

// newText works out the text of a note after an edit.
func (r *run) newText(n *joplin.Item) (string, error) {
	text := lf(n.Body)
	if r.version != "" && r.version != version(text) {
		return "", errors.New("the text changed since that version; read the note again and redo the edit")
	}
	was := text
	switch {
	case r.set["replace"]:
		switch c := strings.Count(text, r.replace); c {
		case 0:
			return "", errors.New("the text in -replace isn't in the note; it has to match exactly")
		case 1:
			text = strings.Replace(text, r.replace, r.with, 1)
		default:
			return "", fmt.Errorf("the text in -replace is in the note %d times; add some of the text around it", c)
		}
	case r.set["append"]:
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += r.appended
	case r.set["body"]:
		text = r.body
	}
	if text == was {
		return n.Body, nil
	}
	if strings.Contains(n.Body, "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return text, nil
}

func edit(r *run) error {
	n, err := r.note(r.args[0], false)
	if err != nil {
		return err
	}
	// Everything that can be wrong is checked before anything is changed.
	id := n.ID()
	if n.Deleted() {
		return fmt.Errorf("this note is in the trash; take it out first with `noteapp restore %s`", id)
	}
	if err := r.st.CanEdit(id); err != nil {
		return err
	}
	text, err := r.newText(n)
	if err != nil {
		return err
	}
	var to *joplin.Item
	if r.set["notebook"] {
		if to, err = r.folder(r.notebook); err != nil {
			return err
		}
	}
	if r.set["done"] && !n.IsTodo() && !r.todo {
		return errors.New("this note isn't a to-do; add -todo to make it one")
	}

	if text != n.Body {
		conflict, err := r.st.SaveBody(n, text)
		if err != nil {
			return err
		}
		if conflict {
			return errors.New("the note was changed at the same time, so this edit went under Conflicts; read the note again and redo it")
		}
	}
	if r.set["title"] {
		if err := r.st.SetTitle(id, r.title); err != nil {
			return err
		}
	}
	if to != nil && to.ID() != n.ParentID() {
		if err := r.st.MoveNote(id, to.ID()); err != nil {
			return err
		}
	}
	if r.set["todo"] && r.todo != n.IsTodo() {
		if err := r.st.ToggleTodo(id); err != nil {
			return err
		}
	}
	if r.set["done"] && r.done != n.Done() {
		if err := r.st.ToggleDone(id); err != nil {
			return err
		}
	}
	if len(r.tags)+len(r.untags) > 0 {
		var tags []string
		for _, t := range append(r.st.TagsOf(id), r.tags...) {
			keep := true
			for _, u := range r.untags {
				keep = keep && !strings.EqualFold(oneLine(t), u)
			}
			if keep {
				tags = append(tags, t)
			}
		}
		if err := r.st.SetTags(id, tags); err != nil {
			return err
		}
	}
	return r.show(id, false)
}

func trash(r *run) error {
	n, err := r.note(r.args[0], false)
	if err != nil {
		return err
	}
	if n.Deleted() {
		return errors.New("this note is in the trash already")
	}
	if err := r.st.Trash(n.ID()); err != nil {
		return err
	}
	return r.show(n.ID(), false)
}

func restore(r *run) error {
	n, err := r.note(r.args[0], true)
	if err != nil {
		return err
	}
	if !n.Deleted() {
		return errors.New("this note isn't in the trash")
	}
	fallback := ""
	if r.notebook != "" {
		f, err := r.folder(r.notebook)
		if err != nil {
			return err
		}
		fallback = f.ID()
	}
	if err := r.st.Restore(n.ID(), fallback); err != nil {
		if fallback == "" {
			return fmt.Errorf("%w, or pick another one with -notebook", err)
		}
		return err
	}
	return r.show(n.ID(), false)
}
