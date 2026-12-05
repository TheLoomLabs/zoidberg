# Try the demo

You need Go 1.27.4 or later and a Unix-like OS (Linux or macOS).

```sh
git clone https://github.com/TheLoomLabs/zoidberg.git
cd zoidberg
```

The repository includes a small demo tool. `demo notes site publish` creates a directory,
writes a page into it and publishes it. The publish step fails unless `DEMO_PUBLISH_OK` is
set, so you can see a failure and a resume. The demo works in `zoidberg-demo` under your
temporary directory, so the paths you see may differ from the ones below.

See its configuration:

<!-- stranger: demo-config -->
```console
$ go run ./examples/demo notes config show
dir=/tmp/zoidberg-demo
```

Preview the run. It shows what each step would change, and changes nothing:

<!-- stranger: demo-dry-run -->
```console
$ go run ./examples/demo notes site publish --dry-run
would-apply create-dir
    create directory /tmp/zoidberg-demo
would-apply write-page
    create /tmp/zoidberg-demo/index.html (1 line)
    @@ -0,0 +1,1 @@
    +<h1>notes</h1>
would-apply publish
```

Run it. The first two steps succeed and the publish step fails:

<!-- stranger: demo-run -->
```console
$ go run ./examples/demo notes site publish
applied     create-dir
applied     write-page
failed      publish
Error: step "publish": apply: sh -c [ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1" sh /tmp/zoidberg-demo/PUBLISHED: exit status 1: publish target unavailable (set DEMO_PUBLISH_OK=1)
exit status 1
```

Fix the cause and resume. The completed steps aren't run again:

<!-- stranger: demo-resume -->
```console
$ DEMO_PUBLISH_OK=1 go run ./examples/demo notes site publish --resume
resumed     create-dir
resumed     write-page
applied     publish
```

Run it again. Every check now says done, so nothing changes:

<!-- stranger: demo-again -->
```console
$ go run ./examples/demo notes site publish
skipped     create-dir
skipped     write-page
skipped     publish
```

The audit log of all three runs is in
`${XDG_STATE_HOME:-$HOME/.local/state}/demo/notes/site/publish/audit.jsonl` (this action has no parameters; for one that has, there is a folder
named by a hash of the values under `publish/`, and `demo runs` lists the runs without your finding the file).

Take the site down again with `demo notes site unpublish`. It needs a real terminal, since you type the answers to it: with
input from a pipe or a script it stops at the first question, changes nothing and exits with code 3 (`go run` prints that as
`exit status 3` and exits 1 itself, whatever the tool's code was: `go build -o demo ./examples/demo` gives a binary whose exit code you can read
with `echo $?`). It asks before changing anything,
showing the plan of its steps, and one step is done by hand: it waits until you say it's done.
Any answer but `yes` stops the run, and `--resume` asks again:

```console
$ go run ./examples/demo notes site unpublish
asking      confirm
    would-ask   tell-readers
    would-apply unpublish
        remove file /tmp/zoidberg-demo/PUBLISHED (0 bytes)
    would-apply delete-dir
        remove directory /tmp/zoidberg-demo and the 2 entries in it
Proceed? Type yes to go on; anything else stops the run: yes
confirmed   confirm
asking      tell-readers
    Post a notice that the notes site is going away.
    Link to the archive at https://example.com/notes-archive.
Type yes when this is done; anything else stops the run: yes
confirmed   tell-readers
applied     unpublish
applied     delete-dir
```

That deletes the `zoidberg-demo` directory too, so `publish` starts over from the beginning.
