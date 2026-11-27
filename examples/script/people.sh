#!/bin/sh
# An inventory: prints the targets as JSON, here a fixed list. A real one asks
# something that knows the hosts, such as
#   aws ec2 describe-instances ... | jq '{targets: ...}'
# or `terraform output -json`. A target is a name and its settings: the
# parameters that say where the run goes. Policy (rules, confirm, windows)
# is not printed here; it is in targets.json.
cat <<'JSON'
{"targets": {
  "ada":   {"settings": {"name": "ada"}},
  "grace": {"settings": {"name": "grace"}},
  "linus": {"settings": {"name": "linus"}}
}}
JSON
