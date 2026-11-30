# certrotate: renew a web server's certificate and reload nginx

`certrotate web cert rotate` renews a Let's Encrypt certificate with certbot on one web server and
reloads nginx there, then checks that nginx serves the new one. The prod rotation runs it on each
server in turn, with the first one as a canary:

```sh
certrotate --target staging web cert rotate --dry-run
certrotate --targets 'web-*' --canary 1 --max-failures 0 web cert rotate
```

`--canary 1` rotates `web-1` first and the rest only if it succeeded; `--max-failures 0` stops at the
first failure. Each host is its own run, with its own gate, lock and `--resume`. The diagram and the
steps are in [DOCS.md](DOCS.md); the targets are in [targets.json](targets.json) (`.invalid` hosts,
nothing real).

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `confirm-rotation` | a person says yes (asked on every run, in every environment) | |
| `renew-cert` | `sudo -n openssl x509 -checkend` says the certificate on disk stays valid for `min-days` more | which CA issued it; whether another host needs the same certificate |
| `reload-nginx` | the SHA-256 fingerprint of the certificate nginx serves for `site` (`openssl s_client -servername`) is the fingerprint of the file on disk (read with `sudo -n`) | a load balancer or CDN in front, which serves its own; a server that doesn't answer TLS at `listen` (default `127.0.0.1:443`): then the check never passes and every run reloads, so set `listen` |

The ssh user needs passwordless sudo (`sudo -n`) for certbot, openssl, nginx and systemctl: the checks
read the certificate as root too, because certbot's `live/` directory is root-only, and a check that
can't read it is an error, not "not done".

Renewing and reloading are two steps with their own checks. If certbot succeeds and the reload
fails, a rerun, or `--resume`, renews nothing and reloads: a single step that did both would see the
valid certificate on disk and skip the reload, and nginx would go on serving the old one.

`min-days` is 1 to 30. certbot renews a certificate only inside its own renewal window, 30 days
before expiry by default: a larger number would make `certbot renew` exit 0 without renewing, and the
step would claim success with an old certificate. The apply runs the same `-checkend` test after
certbot, so a certbot that did nothing fails the step.

This is for a certificate each server renews for itself. A certificate shared by several servers is
renewed once, in one place, and copied to them: then the process is the copy and the reload, not
certbot on every host.

## Copy it into your tool

1. Copy `web_cert_rotate_action.go` and `web_cert_rotate_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new web cert rotate`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your hosts, sites and certificate
   names, and keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because your
   tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action, and your targets file is yours.

Change the names, the `liveDir` if your certificates aren't under `/etc/letsencrypt/live`, and
`sshHost` if your hosts need a key file or a known_hosts of their own (`sshexec.Client` has the
fields). The tests run the action's own steps against a simulated server, so they keep working
after you change it, and they fail if a step's check or apply is made to do nothing.
