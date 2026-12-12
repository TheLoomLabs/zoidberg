# The gallery

Nine finished processes you can start from, each a small tool in [`examples/gallery`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery) written the way the guides ask: a check on every step, one effect per step, a confirmation before the first change, secrets as references, targets for what differs by environment, and tests that run the real steps against simulated hosts and catch a step made to do nothing.

Pick the one closest to yours, read its diagram and its README (what each step checks, and what the check can't see), copy it into your own tool and change the names. Each README says how in four lines: copy the action file and its test, run `zoidberg new` to register it, merge the targets, and regenerate the docs. [Writing actions](guides/writing-actions.md) explains the shape they share, and [Testing a process](guides/testing.md) how their tests work.

They ran against fakes: no real server, cluster, provider or database. Each README ends with what is not proved, and each is meant to be run with `--dry-run` against staging first, which runs only the checks.

## certrotate: Renew a web server's certificate

Renews a Let's Encrypt certificate with certbot on one web server and reloads nginx, then checks that nginx serves the new one by its fingerprint. Run it on several servers one at a time with a canary (`--targets 'web-*' --canary 1`).

```mermaid
flowchart TD
    p(["parameters: --host, --user, --site, --cert-name, --listen, --min-days"])
    s1{"1. confirm-rotation<br/>asks a person"}
    p --> s1
    s2["2. renew-cert<br/>times out after 5m"]
    s1 --> s2
    s3["3. reload-nginx<br/>times out after 1m"]
    s2 --> s3
```

The [README](../examples/gallery/certrotate/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/certrotate/DOCS.md) has every flag and step; the code is in [`examples/gallery/certrotate`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/certrotate).

## clientonboard: Onboard a client from a template

Creates a client's PostgreSQL role and database, its folder on the file server and its DNS name, each marked as the client's so a rerun passes and a name clash is refused; a person merges the config entry and sends the welcome.

```mermaid
flowchart TD
    p(["parameters: --client, --host, --port, --sslmode, --admin-user, --admin-password…"])
    s1["1. check-names"]
    p --> s1
    s2{"2. confirm-onboarding<br/>asks a person"}
    s1 --> s2
    s3["3. create-role"]
    s2 --> s3
    s4["4. grant-role-to-admin"]
    s3 --> s4
    s5["5. create-database"]
    s4 --> s5
    s6["6. create-folder"]
    s5 --> s6
    s7["7. create-dns-record"]
    s6 --> s7
    s8[/"8. add-to-config-repo<br/>by hand"/]
    s7 --> s8
    s9[/"9. welcome-the-client<br/>by hand"/]
    s8 --> s9
```

The [README](../examples/gallery/clientonboard/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/clientonboard/DOCS.md) has every flag and step; the code is in [`examples/gallery/clientonboard`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/clientonboard).

## deployrollback: Roll a service back from a bad deploy

Reads which version a service runs and how often it fails, and shows both before it asks anything. Then, after a confirmation, it puts the last good version back, waits until the error rate is under the limit (at most ten minutes by default), and a person posts the status and opens the follow-up. Going back can be undone with `--revert`, which puts the bad version on again; the status post can't be taken back. A rerun of a finished rollback changes nothing.

```mermaid
flowchart TD
    p(["parameters: --api, --token, --service, --bad-version, --good-version, --max-err…"])
    s1["1. diagnose"]
    p --> s1
    s2{"2. confirm-rollback<br/>asks a person"}
    s1 --> s2
    s3["3. roll-back<br/>undo: put-bad-version-back"]
    s2 --> s3
    s4["4. wait-for-recovery<br/>waits up to 10m for its check to say done, checking every 15s"]
    s3 --> s4
    s5[/"5. post-status-and-open-follow-up<br/>by hand"/]
    s4 --> s5
```

The [README](../examples/gallery/deployrollback/README.md) says what each step reads and can't see, and why the question can't show the measured rate; [DOCS.md](../examples/gallery/deployrollback/DOCS.md) has every flag and step; the code is in [`examples/gallery/deployrollback`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/deployrollback).

## dnscutover: Cut a DNS record over to a new address

Lowers the TTL, waits it out, asks again, changes the record, checks public resolvers until each answers with the new address, and sets the TTL back. A rerun of a finished cutover changes nothing.

```mermaid
flowchart TD
    p(["parameters: --api, --token, --zone, --name, --new-value, --ttl, --low-ttl, --re…"])
    s1["1. check-record"]
    p --> s1
    s2{"2. confirm-cutover<br/>asks a person"}
    s1 --> s2
    s3["3. lower-ttl"]
    s2 --> s3
    s4["4. wait-old-ttl<br/>waits up to 1h15m for its check to say done, checking every 15s"]
    s3 --> s4
    s5{"5. confirm-switch<br/>asks a person"}
    s4 --> s5
    s6["6. change-record"]
    s5 --> s6
    s7["7. verify-1.1.1.1<br/>waits up to 3m for its check to say done, checking every 15s"]
    s6 --> s7
    s8["8. verify-9.9.9.9<br/>waits up to 3m for its check to say done, checking every 15s"]
    s7 --> s8
    s9["9. raise-ttl"]
    s8 --> s9
```

The [README](../examples/gallery/dnscutover/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/dnscutover/DOCS.md) has every flag and step; the code is in [`examples/gallery/dnscutover`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/dnscutover).

## nodeupgrade: Upgrade a Kubernetes worker node's kubelet

Cordons a node, drains it through the eviction API, upgrades its kubelet within the minor version, waits until it is Ready on the new version and uncordons it, with guards against the wrong cluster, the wrong host and a downgrade. A cordon an operator made is left alone.

```mermaid
flowchart TD
    p(["parameters: --node, --version, --context, --api-server, --host, --user, --drain…"])
    s1["1. check-cluster"]
    p --> s1
    s2{"2. confirm-upgrade<br/>asks a person"}
    s1 --> s2
    s3["3. mark-node"]
    s2 --> s3
    s4["4. cordon"]
    s3 --> s4
    s5["5. drain<br/>times out after 7m"]
    s4 --> s5
    s6["6. upgrade-kubelet<br/>times out after 10m"]
    s5 --> s6
    s7["7. restart-kubelet<br/>times out after 2m"]
    s6 --> s7
    s8["8. wait-ready<br/>waits up to 10m for its check to say done, checking every 10s"]
    s7 --> s8
    s9["9. uncordon"]
    s8 --> s9
    s10["10. unmark-node"]
    s9 --> s10
```

The [README](../examples/gallery/nodeupgrade/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/nodeupgrade/DOCS.md) has every flag and step; the code is in [`examples/gallery/nodeupgrade`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/nodeupgrade).

## offboard: Offboard an employee

Looks an employee up at the identity provider and shows who it is, then (with a second person's confirmation on prod) suspends the account, ends its sessions, deactivates their SaaS account over SCIM and removes them from the GitHub organization; a person collects the equipment and hands over the files. Suspending and deactivating can be undone with `--revert`; ended sessions and a removed member can't. A rerun of a finished offboarding changes nothing.

```mermaid
flowchart TD
    p(["parameters: --employee, --github-login, --scim-url, --idp-api, --idp-token, --s…"])
    s1["1. find-employee"]
    p --> s1
    s2{"2. confirm-offboarding<br/>asks a person"}
    s1 --> s2
    s3["3. suspend-account<br/>undo: reactivate-account"]
    s2 --> s3
    s4["4. end-sessions"]
    s3 --> s4
    s5["5. deactivate-saas-account<br/>undo: reactivate-saas-account"]
    s4 --> s5
    s6["6. remove-from-github"]
    s5 --> s6
    s7[/"7. hand-over-equipment-and-files<br/>by hand"/]
    s6 --> s7
```

The [README](../examples/gallery/offboard/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/offboard/DOCS.md) has every flag and step; the code is in [`examples/gallery/offboard`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/offboard).

## passwordrotate: Rotate a database password with no failed connection

Moves an application to a new PostgreSQL password through two alternating login roles: sets it on the spare role, checks it by logging in, stores it where the application reads it, restarts the application and only then disables the old role.

```mermaid
flowchart TD
    p(["parameters: --host, --port, --database, --sslmode, --admin-user, --admin-passwo…"])
    s1["1. check-roles"]
    p --> s1
    s2{"2. confirm-rotation<br/>asks a person"}
    s1 --> s2
    s3["3. set-new-password"]
    s2 --> s3
    s4["4. update-secret"]
    s3 --> s4
    s5["5. restart-app<br/>times out after 2m"]
    s4 --> s5
    s6["6. wait-old-sessions-gone<br/>waits up to 2m for its check to say done, checking every 5s"]
    s5 --> s6
    s7["7. retire-old-role"]
    s6 --> s7
```

The [README](../examples/gallery/passwordrotate/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/passwordrotate/DOCS.md) has every flag and step; the code is in [`examples/gallery/passwordrotate`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/passwordrotate).

## pgfailover: Fail over to a standby with the old primary fenced

Checks that the standby has caught up, asks for confirmation, waits for the old primary to be shown stopped, promotes the standby, points the application at it and restarts it. The fence is read from the old primary alone.

```mermaid
flowchart TD
    p(["parameters: --old-primary, --old-unit, --old-port, --candidate, --candidate-por…"])
    s1["1. check-candidate"]
    p --> s1
    s2{"2. confirm-failover<br/>asks a person"}
    s1 --> s2
    s3[/"3. fence-old-primary<br/>by hand"/]
    s2 --> s3
    s4["4. promote-candidate<br/>times out after 2m"]
    s3 --> s4
    s5["5. repoint-app"]
    s4 --> s5
    s6["6. restart-app<br/>times out after 2m"]
    s5 --> s6
    s7[/"7. rebuild-old-primary<br/>by hand"/]
    s6 --> s7
```

The [README](../examples/gallery/pgfailover/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/pgfailover/DOCS.md) has every flag and step; the code is in [`examples/gallery/pgfailover`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/pgfailover).

## restoredrill: Prove a backup restores

Restores the newest dump into a scratch database on a scratch server that says it is one, checks the data is there and fresh, writes a report and drops the scratch database. It never touches production.

```mermaid
flowchart TD
    p(["parameters: --scratch-host, --port, --sslmode, --db-user, --db-password, --scra…"])
    s1["1. check-target"]
    p --> s1
    s2["2. check-backup"]
    s1 --> s2
    s3{"3. confirm-drill<br/>asks a person"}
    s2 --> s3
    s4["4. create-scratch-db"]
    s3 --> s4
    s5["5. restore-backup<br/>times out after 30m"]
    s4 --> s5
    s6["6. verify-restore"]
    s5 --> s6
    s7["7. record-result"]
    s6 --> s7
    s8["8. drop-scratch-db"]
    s7 --> s8
```

The [README](../examples/gallery/restoredrill/README.md) says what each step reads and can't see; [DOCS.md](../examples/gallery/restoredrill/DOCS.md) has every flag and step; the code is in [`examples/gallery/restoredrill`](https://github.com/TheLoomLabs/zoidberg/tree/main/examples/gallery/restoredrill).
