package ui

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// AccountSettings is what the account form submits.
type AccountSettings struct {
	// URL is the address as typed.
	URL, Email string
	// Password is blank to use the saved one.
	Password    string
	InsecureTLS bool
}

// AccountInfo describes the account that is set up.
type AccountInfo struct {
	URL, Email  string
	InsecureTLS bool
	// These name the environment variable a value comes from; it can't be
	// changed in the app then.
	URLEnv, EmailEnv, PasswordEnv string
}

// Connection is an account that was logged in to.
type Connection struct {
	Options Options
	Account AccountInfo
	// KeyringErr is set when the password couldn't be saved in the OS
	// keyring. SavePlaintext then puts it in the config file.
	KeyringErr    error
	SavePlaintext func() error
}

// ErrPasswordNeeded means no password is saved, so one must be typed.
var ErrPasswordNeeded = errors.New("no saved password")

// AppOptions sets up an App.
type AppOptions struct {
	// Main shows the notes of the account that is set up; nil without one.
	Main    *Options
	Account AccountInfo
	// Connect logs in to an account, saves it and opens its notes.
	Connect func(context.Context, AccountSettings) (Connection, error)
	// OpenForm starts with the account form, showing Problem if set.
	OpenForm         bool
	Problem          error
	OpaqueBackground bool
}

// App is the whole program: the notes of one account, and the form to set up
// the account or change to another.
type App struct {
	opts          AppOptions
	main          *Model // nil until an account is set up
	form          *accountForm
	init          tea.Cmd
	width, height int
}

// NewApp builds the program.
func NewApp(opts AppOptions) *App {
	a := &App{opts: opts}
	if opts.Main != nil {
		a.main = New(*opts.Main)
	}
	if opts.Main == nil || opts.OpenForm || opts.Problem != nil {
		a.init = a.openForm()
		if opts.Problem != nil {
			problem, field := explain(opts.Problem)
			a.init = a.form.failed(problem, opts.Problem, field)
		}
	}
	return a
}

// Session returns the options of the account in use, or nil.
func (a *App) Session() *Options {
	if a.main == nil {
		return nil
	}
	return &a.main.opts
}

// Close stops background work.
func (a *App) Close() {
	if a.form != nil && a.form.cancel != nil {
		a.form.cancel()
	}
	if a.main != nil {
		a.main.Close()
	}
}

type (
	openAccountMsg struct{}
	connectedMsg   struct {
		conn Connection
		err  error
	}
	spinMsg struct{}
)

// connectTimeout bounds an attempt to log in.
const connectTimeout = 45 * time.Second

func spin() tea.Cmd { return tea.Tick(fastTick, func(time.Time) tea.Msg { return spinMsg{} }) }

// Init implements tea.Model.
func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.init, tea.SetWindowTitle("noteapp")}
	if a.main != nil {
		cmds = append(cmds, a.main.Init())
	}
	return tea.Batch(cmds...)
}

// Update implements tea.Model.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var formCmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
	case openAccountMsg:
		return a, a.openForm()
	case connectedMsg:
		return a, a.onConnected(msg)
	case spinMsg:
		if a.form != nil && a.form.testing {
			a.form.frame++
			return a, spin()
		}
		return a, nil
	case tea.KeyMsg:
		if a.form != nil {
			return a, a.onFormKey(msg)
		}
	case tea.MouseMsg:
		if a.form != nil {
			return a, nil
		}
	default:
		if a.form != nil && a.form.focus < fieldInsecure { // the blinking cursor
			in := &a.form.inputs[a.form.focus]
			*in, formCmd = in.Update(msg)
		}
	}
	if a.main == nil {
		return a, formCmd
	}
	_, cmd := a.main.Update(msg)
	return a, tea.Batch(formCmd, cmd)
}

// View implements tea.Model.
func (a *App) View() string {
	if a.form == nil {
		return a.main.View()
	}
	if a.width == 0 || a.height == 0 {
		return "starting noteapp…"
	}
	if a.width < minWidth || a.height < minHeight {
		return "terminal too small for noteapp"
	}
	var screen string
	if a.main != nil {
		screen = a.main.View()
	} else {
		screen = clampLines("", a.height)
		if a.opts.OpaqueBackground {
			screen = paint(screen, cBase, a.width)
		}
	}
	card := a.viewForm()
	if a.opts.OpaqueBackground {
		card = paint(card, cMantle, lipgloss.Width(card))
	}
	return overlay(screen, card, a.width)
}

func (a *App) onConnected(msg connectedMsg) tea.Cmd {
	if msg.err != nil {
		if a.form == nil {
			return nil
		}
		problem, field := explain(msg.err)
		return a.form.failed(problem, msg.err, field)
	}
	conn := msg.conn
	a.form, a.opts.Account = nil, conn.Account
	var cmd tea.Cmd
	if a.main != nil && a.main.opts.Store == conn.Options.Store {
		cmd = a.main.reconnect(conn.Options)
	} else {
		old := a.main
		a.main = New(conn.Options)
		a.main.Update(tea.WindowSizeMsg{Width: a.width, Height: a.height})
		cmd = a.main.Init()
		if old != nil {
			old.Close()
			_ = old.opts.Store.Close()
		}
	}
	a.main.flashInfo("connected to " + hostOf(conn.Account.URL))
	if conn.KeyringErr != nil {
		a.main.dialog = &dialog{
			title: "Save the password as plain text?",
			hint: fmt.Sprintf("You are connected, but the OS keyring didn't take the password (%v). "+
				"It can go in noteapp's config file instead, readable by anyone who can read your files. "+
				"Otherwise noteapp asks for it next time.", conn.KeyringErr),
			confirm: func() tea.Cmd {
				if err := conn.SavePlaintext(); err != nil {
					a.main.flashError(err)
				}
				return nil
			},
		}
	}
	return cmd
}

// reconnect goes on with a new login to the same account.
func (m *Model) reconnect(opts Options) tea.Cmd {
	m.cancel()
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.opts.Sync, m.opts.Download, m.opts.Label = opts.Sync, opts.Download, opts.Label
	m.syncing, m.syncErr = false, nil
	return m.startSync()
}

// explain says in plain words what went wrong, and which field of the form
// most likely needs fixing.
func explain(err error) (string, int) {
	switch {
	case errors.Is(err, ErrPasswordNeeded):
		return "There's no saved password for this account. Enter it.", fieldPassword
	case errors.Is(err, context.Canceled):
		return "Canceled.", fieldURL
	}
	switch joplin.Diagnose(err) {
	case joplin.ProblemUnreachable:
		return "Couldn't reach the server. Check the address and port, and that the server is running.", fieldURL
	case joplin.ProblemTimeout:
		return "The server didn't answer in time. Check the address, or try again.", fieldURL
	case joplin.ProblemLogin:
		return "The server refused the login. Check the email and password.", fieldPassword
	case joplin.ProblemMFA:
		return "This account uses two-factor login, which Joplin Server doesn't allow for apps like noteapp.", fieldEmail
	case joplin.ProblemCertificate:
		return "The server's certificate isn't trusted. If it's your own server with a self-signed certificate, allow it below.", fieldInsecure
	case joplin.ProblemPlainHTTP:
		return "This server doesn't use https. To connect anyway, type http:// in front of the address; your password and notes then travel unencrypted.", fieldURL
	case joplin.ProblemNotJoplin:
		return "Something answered at that address, but it isn't a Joplin Server. Check the address.", fieldURL
	case joplin.ProblemOrigin:
		return "The server is set up for another address. Use the one in its APP_BASE_URL setting.", fieldURL
	}
	return "That didn't work.", fieldURL
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

// --- the form ---

// Fields of the account form, in tab order.
const (
	fieldURL = iota
	fieldEmail
	fieldPassword
	fieldInsecure // the self-signed certificate checkbox
	numFields
)

var (
	fieldLabels = [fieldInsecure]string{"Address", "Email", "Password"}
	fieldAsks   = [fieldInsecure]string{"Enter your server's address.", "Enter your email.", "Enter your password."}
)

// accountForm keeps what was typed when an attempt fails, so that only the
// wrong field needs fixing.
type accountForm struct {
	inputs   [fieldInsecure]textinput.Model
	locked   [fieldInsecure]string // environment variable the value comes from
	insecure bool
	focus    int
	saved    AccountInfo // the account in use; empty when setting up the first
	// needPassword: there is no saved one, or it is wrong.
	needPassword bool

	testing bool
	cancel  context.CancelFunc
	frame   int
	problem string // why the last attempt failed
	detail  string // the error behind it
}

func (a *App) openForm() tea.Cmd {
	info := a.opts.Account
	f := &accountForm{
		insecure: info.InsecureTLS,
		locked:   [fieldInsecure]string{info.URLEnv, info.EmailEnv, info.PasswordEnv},
	}
	if a.main != nil {
		f.saved = info
	}
	f.needPassword = a.main == nil && info.PasswordEnv == ""
	for i, placeholder := range []string{"e.g. notes.example.com or 192.168.1.10:22300", "the one you log in to Joplin Server with", ""} {
		in := textinput.New()
		in.Placeholder, in.CharLimit = placeholder, 500
		styleInput(&in)
		in.Prompt = ""
		f.inputs[i] = in
	}
	f.inputs[fieldURL].SetValue(info.URL)
	f.inputs[fieldEmail].SetValue(info.Email)
	f.inputs[fieldPassword].EchoMode = textinput.EchoPassword
	f.inputs[fieldPassword].EchoCharacter = '•'
	a.form = f
	first := fieldURL
	if a.main == nil {
		first = max(first, f.missing())
	}
	return f.focusOn(f.editable(first, 1))
}

func (f *accountForm) settings() AccountSettings {
	return AccountSettings{
		URL:         strings.TrimSpace(f.inputs[fieldURL].Value()),
		Email:       strings.TrimSpace(f.inputs[fieldEmail].Value()),
		Password:    f.inputs[fieldPassword].Value(),
		InsecureTLS: f.insecure,
	}
}

// switching reports whether the form is about another account than the one in
// use.
func (f *accountForm) switching() bool {
	s := f.settings()
	return f.saved.URL != "" && (s.URL != f.saved.URL || s.Email != f.saved.Email)
}

// missing returns the first field that has to be filled in, or -1.
func (f *accountForm) missing() int {
	s := f.settings()
	switch {
	case s.URL == "":
		return fieldURL
	case s.Email == "":
		return fieldEmail
	case s.Password == "" && f.needPassword:
		return fieldPassword
	}
	return -1
}

// editable returns field i, or the next one in a direction that isn't locked.
func (f *accountForm) editable(i, delta int) int {
	for i < fieldInsecure && f.locked[i] != "" {
		i = (i + delta + numFields) % numFields
	}
	return i
}

func (f *accountForm) focusOn(i int) tea.Cmd {
	f.focus = i
	var cmd tea.Cmd
	for j := range f.inputs {
		if j == i {
			cmd = f.inputs[j].Focus()
		} else {
			f.inputs[j].Blur()
		}
	}
	return cmd
}

func (f *accountForm) move(delta int) tea.Cmd {
	return f.focusOn(f.editable((f.focus+delta+numFields)%numFields, delta))
}

func (a *App) onFormKey(msg tea.KeyMsg) tea.Cmd {
	f, key := a.form, msg.String()
	switch {
	case key == "ctrl+c":
		return tea.Quit
	case f.testing:
		if key == "esc" {
			f.cancel() // the attempt comes back as canceled
		}
		return nil
	}
	switch key {
	case "esc":
		if a.main == nil {
			return tea.Quit
		}
		a.form = nil
		return nil
	case "tab", "down":
		return f.move(1)
	case "shift+tab", "up":
		return f.move(-1)
	case "enter":
		return a.submit()
	}
	if f.focus == fieldInsecure {
		if key == " " || key == "x" {
			f.insecure = !f.insecure
		}
		return nil
	}
	var cmd tea.Cmd
	f.inputs[f.focus], cmd = f.inputs[f.focus].Update(msg)
	return cmd
}

// submit tries to log in once every field is filled in; until then enter
// moves on to the next empty one.
func (a *App) submit() tea.Cmd {
	f := a.form
	if i := f.missing(); i >= 0 {
		f.problem, f.detail = "", ""
		if i <= f.focus {
			f.problem = fieldAsks[i]
		}
		return f.focusOn(i)
	}
	f.testing, f.problem, f.detail = true, "", ""
	for i := range f.inputs {
		f.inputs[i].Blur()
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	f.cancel = cancel
	s, connect := f.settings(), a.opts.Connect
	return tea.Batch(spin(), func() tea.Msg {
		defer cancel()
		conn, err := connect(ctx, s)
		return connectedMsg{conn, err}
	})
}

// failed shows why an attempt failed, and goes to the field to fix.
func (f *accountForm) failed(problem string, err error, field int) tea.Cmd {
	f.testing, f.problem, f.detail = false, problem, cleanLine(err.Error())
	if err == ErrPasswordNeeded || errors.Is(err, context.Canceled) {
		f.detail = "" // adds nothing
	}
	if field == fieldPassword && f.locked[fieldPassword] == "" {
		f.needPassword = true
		f.inputs[fieldPassword].SetValue("")
	}
	return f.focusOn(f.editable(field, 1))
}

func (a *App) viewForm() string {
	f := a.form
	w := max(38, min(a.width-4, 72))
	inner := w - 2
	const labelW = 10
	gutter := func(focused bool) string {
		if focused {
			return " " + fg(cTeal).Render("▌") + " "
		}
		return "   "
	}
	lines := []string{""}
	text := func(style lipgloss.Style, lead, s string) {
		pad := strings.Repeat(" ", ansi.StringWidth(lead))
		for i, l := range strings.Split(ansi.Wrap(s, inner-5-len(pad), ""), "\n") {
			if i > 0 {
				lead = pad
			}
			lines = append(lines, "   "+style.Render(lead+l))
		}
	}

	switch {
	case !f.needPassword && f.switching():
		f.inputs[fieldPassword].Placeholder = "blank if this account was used here before"
	case !f.needPassword:
		f.inputs[fieldPassword].Placeholder = "saved; leave blank to keep it"
	default:
		f.inputs[fieldPassword].Placeholder = ""
	}
	for i := range f.inputs {
		focused := f.focus == i && !f.testing
		label := sDim.Render(fit(fieldLabels[i], labelW))
		if focused {
			label = fg(cTeal).Bold(true).Render(fit(fieldLabels[i], labelW))
		}
		var value string
		if env := f.locked[i]; env != "" {
			v := cleanLine(f.inputs[i].Value())
			if i == fieldPassword {
				v = "••••••"
			}
			value = sSub.Render(v) + sFaint.Render("  set by "+env)
		} else {
			f.inputs[i].Width = max(1, inner-labelW-6)
			value = f.inputs[i].View()
		}
		lines = append(lines, gutter(focused)+label+" "+value)
	}
	check, style := "[ ]", sSub
	if f.insecure {
		check = "[x]"
	}
	focused := f.focus == fieldInsecure && !f.testing
	if focused {
		style = fg(cTeal).Bold(true)
	}
	lines = append(lines, gutter(focused)+style.Render(check+" Allow a self-signed certificate"), "")

	switch {
	case f.testing:
		lines = append(lines, "   "+fg(cTeal).Render(spinnerFrames[f.frame%len(spinnerFrames)])+sSub.Render(" Connecting…"))
	case f.problem != "":
		text(sError, "✗ ", f.problem)
		if f.detail != "" {
			text(sFaint, "  ", f.detail)
		}
	case f.switching():
		text(sSub, "", "The notes of "+f.saved.Email+" stay on this computer, apart from the other account's. Switch back at any time.")
		if n := a.main.opts.Store.Pending(); n > 0 {
			text(fg(cYellow), "! ", plural(n, "change hasn't", "changes haven't")+" reached "+hostOf(f.saved.URL)+
				" yet. They wait until you switch back; to send them first, press esc and s.")
		}
	case f.saved.URL != "":
		text(sDim, "", "Change the address or email to switch to another server or user.")
	default:
		text(sDim, "", "Use the address you open Joplin Server with in your browser. The account must have been synced with a Joplin app at least once.")
	}

	hints := []helpEntry{{"enter", "connect"}, {"tab", "next"}, {"esc", "cancel"}}
	switch {
	case f.testing:
		hints = []helpEntry{{"esc", "cancel"}}
	case f.focus == fieldInsecure:
		hints[1] = helpEntry{"space", "tick"}
	}
	if a.main == nil && !f.testing {
		hints[2].desc = "quit"
	}
	row := "  "
	for _, h := range hints {
		row += " " + keyBadge(h.keys) + " " + sDim.Render(h.desc) + " "
	}
	lines = append(lines, "", row)

	title := "Welcome to noteapp"
	if f.saved.URL != "" {
		title = "Server and account"
	}
	return box(w, min(a.height, len(lines)+2), title, "", strings.Join(lines, "\n"), cTeal, true)
}
