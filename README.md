# noteapp

A terminal client for notes kept on a self-hosted [Joplin Server](https://joplinapp.org). It syncs
directly with the server, so no Joplin app has to be running, and your other Joplin apps see the
same notes. Single binary, in Catppuccin Mocha colors.

<p align="center">
  <img src="docs/screenshot.svg" alt="noteapp with notebooks and tags, a list of notes, and a rendered note side by side" width="100%">
</p>

## Features

- Notebooks and tags, note list with previews, and the note side by side
- To-dos and instant full-text search
- Rendered Markdown; edit in your own editor
- Create, rename, move, tag, tick, trash and restore
- Open links, linked notes and attachments
- Works offline: notes are kept on this computer and changes are sent when the server is back
- Password kept in the OS keyring

Not supported: end-to-end encryption (such accounts open read-only), note history, adding
attachments, emptying the trash and Joplin Cloud (untested).

## Install

You need [Go](https://go.dev/dl/). In this folder:

```sh
go install .
```

The binary lands in `$(go env GOPATH)/bin`. Then run `noteapp`; the first launch asks for your
server's URL, email and password. The account must have been synced with a Joplin app at least once.

See [`config.example.toml`](config.example.toml) for all options.

| Command | |
|---|---|
| `noteapp` | open the app |
| `noteapp --setup` | change the server or password |
| `noteapp --sync` | sync once and exit |
| `noteapp --reset` | delete the local copy and download everything again next time |

## Keys

Three panes: notebooks and tags, the notes in the selected one, and the note. Move between them with
`←` `→` (or `h` `l`), or click. Narrower terminals show two panes or one, around the one you are in.

| Notes | | Moving around | |
|---|---|---|---|
| `n` | new note (to-do under To-dos) | `←` / `→` | previous / next pane |
| `e` | edit | `1` `2` `3` | sidebar / list / note |
| `r` | rename | `enter` / `esc` | open / back |
| `x` | tick to-do | `/` | search |
| `c` | turn into to-do / note | `z` | show only the note |
| `t` | tags | `S` | change order |
| `m` | move | `s` | sync now |
| `d` / `R` | trash / restore | `?` | all keys |
| `o` | links and attachments | `q` | quit |
| `y` | copy text | | |

In the sidebar, `N` adds a notebook, `r` renames it, `d` moves it to the trash and `space` folds it.

Search takes words, `"a phrase"`, `-not`, `tag:name`, `notebook:name` and `type:todo`.

## How syncing stays safe

- Before uploading an edit, noteapp checks whether the note changed on the server. Changes to
  different parts are combined. If both sides changed the text, the server's version stays and yours
  is kept under **Conflicts**, where Joplin lists it too.
- Properties noteapp doesn't know are written back untouched.
- It only writes to accounts with a sync format it knows. If a Joplin update changes the format, the
  account becomes read-only until noteapp is updated.
- If the server suddenly has no notes at all, the local copy is kept and the sync stops.

## Development

```sh
go test ./...
```

The sync tests use a built-in fake server. To run them against a real one, start a throwaway Joplin
Server (never one with real notes):

```sh
docker run --rm -p 127.0.0.1:22399:22300 -e APP_BASE_URL=http://localhost:22399 joplin/server
NOTEAPP_TEST_SERVER=http://localhost:22399 go test ./internal/syncer
```
