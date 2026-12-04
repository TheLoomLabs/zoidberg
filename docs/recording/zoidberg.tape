# The recording the README shows. docs/recording/render.sh renders it (CONTRIBUTING.md says how);
# the Stranger workflow runs the commands typed here against the current tool, so that
# the recording can't show what the tool no longer does (internal/docblock reads this file:
# only Type and Enter run anything; "# exit N" above a command is the status it must exit with).

Output zoidberg.gif
Output zoidberg.mp4

Set Shell bash
Set FontSize 18
Set Width 1280
Set Height 580
Set Padding 18
Set Theme "Dracula"
Set TypingSpeed 30ms
Set Framerate 20

# The dull part, not shown: a project to build the tool in, with the library from this checkout.
Hide
Type "export PS1='$ '"
Enter
Type "cd $(mktemp -d)"
Enter
Type "zoidberg init ops >/dev/null && cd ops"
Enter
Type "go mod edit -replace github.com/TheLoomLabs/zoidberg=$ZB_SRC && go mod tidy"
Enter
Wait@120s /\$$/
Type "cp $ZB_SRC/docs/recording/runbook.sh ."
Enter
Type "export PATH=$ZB_SRC/docs/recording/bin:$PATH"
Enter
Type "go build -o ops ."
Enter
Wait@120s /\$$/
Ctrl+L
Show

# An ordinary runbook.
Type "cat runbook.sh"
Enter
Sleep 5s

# Make it a command.
Ctrl+L
Type "zoidberg new app deploy run --from runbook.sh"
Enter
Wait@120s /\$$/
Sleep 4s
Type "go build -o ops ."
Enter
Wait@120s /\$$/

# Look before it acts, then run it: it stops at the step that cannot finish yet.
Ctrl+L
Type "./ops app deploy run --env staging --dry-run"
Enter
Sleep 2s
# exit 1
Type "./ops app deploy run"
Enter
Wait@30s /\$$/
Sleep 3s

# Fix what was wrong, and carry on where it stopped.
Ctrl+L
Type "lbctl mark-drained web-staging"
Enter
Type "./ops app deploy run --resume"
Enter
Wait@30s /\$$/
Sleep 3s

# The record.
Ctrl+L
Type "./ops runs"
Enter
Wait@30s /\$$/
Sleep 4s
