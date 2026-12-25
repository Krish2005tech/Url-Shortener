# How to deploy go.krish.codes to oracle1

**Status: nothing below has been run yet.** This is the plan to review before phase 4. Every
command that changes the server is marked **[changes the server]**. The rest only read.

Target: oracle1 (`ssh oracle`, 129.203.58.226, Ubuntu 22.04, 1 GB RAM + 2 GB swap). It already
runs nginx, certbot, chatroom (8000), Skribix (7001), the todo app (8001, 8002) and PocketBase
(8090). The shortener listens on **127.0.0.1:8003** only. The firewall, the other sites and the
other services are not touched.

| What | Where on the server |
|---|---|
| Program | `/opt/shortener/shortener` (root:root 0755), previous version `shortener.old` |
| Data | `/var/lib/shortener/shortener.db` (folder `shortener:shortener` 0700) |
| Backups | `/var/lib/shortener/backups/shortener-YYYYMMDDTHHMMSSZ.db`, 14 days |
| Service | `/etc/systemd/system/shortener.service` |
| Backup job | `/etc/systemd/system/shortener-backup.service` + `.timer` (03:30 IST) |
| nginx site | `/etc/nginx/sites-available/go.krish.codes`, linked in `sites-enabled` |
| Logs | `journalctl -u shortener`, `journalctl -u shortener-backup` |

---

## 0. Checks first (read only)

On the PC:

```powershell
Resolve-DnsName go.krish.codes -Server 1.1.1.1 -DnsOnly   # must show 129.203.58.226
```

The DNS record you add in Cloudflare: type **A**, name **go**, IPv4 **129.203.58.226**,
proxy status **DNS only (grey cloud)**. certbot (step 6) only runs once this resolves.

On oracle1 (`ssh oracle`):

```bash
sudo ss -ltnp | grep -E ':8003\b' || echo 'port 8003 is free'
free -m
nginx -v
systemctl --version | head -1
ls -l /etc/nginx/sites-enabled/
sudo grep -rn 'shortener\|go.krish.codes' /etc/nginx/ || echo 'no name clash in nginx'
id shortener 2>/dev/null || echo 'no shortener user yet'
```

Stop if port 8003 is in use, or if a `shortener_*` zone or upstream already exists.

## 1. Build and upload (PC)

```powershell
cd D:\Personal\url_shortener\web
npm ci
npm run build
cd ..
go vet ./...
go test ./...
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -trimpath -ldflags "-s -w -X main.version=$(Get-Date -Format 'yyyyMMdd.HHmm')-first" -o bin/shortener .
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
ssh oracle 'mkdir -p ~/shortener-install'
scp bin/shortener deploy/systemd/shortener.service deploy/systemd/shortener-backup.service deploy/systemd/shortener-backup.timer deploy/nginx/go.krish.codes oracle:shortener-install/
```

**[changes the server]** These copy files into `~/shortener-install` only.

## 2. Install the program, user and folders

**[changes the server]**

```bash
sudo useradd --system --user-group --no-create-home --home-dir /var/lib/shortener --shell /usr/sbin/nologin shortener
sudo install -d -o root -g root -m 755 /opt/shortener
sudo install -o root -g root -m 755 ~/shortener-install/shortener /opt/shortener/shortener
sudo install -d -o shortener -g shortener -m 700 /var/lib/shortener
sudo install -o root -g root -m 644 ~/shortener-install/shortener.service ~/shortener-install/shortener-backup.service ~/shortener-install/shortener-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemd-analyze verify /etc/systemd/system/shortener.service /etc/systemd/system/shortener-backup.service /etc/systemd/system/shortener-backup.timer
/opt/shortener/shortener version
```

## 3. Set the two passwords

**[changes the server]** You type these yourself. They need a real terminal, so do it inside an
interactive `ssh oracle` session, or use `ssh -t oracle '…'`:

```bash
sudo -u shortener /opt/shortener/shortener set-password make
sudo -u shortener /opt/shortener/shortener set-password admin
```

Each one asks twice and does not echo. The passwords must be 12-72 bytes, and different from
each other. This creates the database and its tables.

## 4. Start the service

**[changes the server]**

```bash
sudo systemctl enable --now shortener
systemctl status shortener --no-pager
curl -fsS http://127.0.0.1:8003/healthz; echo
sudo ss -ltnp | grep 8003          # must show 127.0.0.1:8003 only
sudo ls -la /var/lib/shortener     # drwx------ shortener shortener
journalctl -u shortener -n 20 --no-pager
```

## 5. nginx site (port 80)

**[changes the server]**

```bash
sudo install -o root -g root -m 644 ~/shortener-install/go.krish.codes /etc/nginx/sites-available/go.krish.codes
sudo ln -s /etc/nginx/sites-available/go.krish.codes /etc/nginx/sites-enabled/go.krish.codes
sudo nginx -t && sudo systemctl reload nginx
curl -s -o /dev/null -w '%{http_code}\n' -H 'Host: go.krish.codes' http://127.0.0.1/healthz   # 200
```

If `nginx -t` fails, nothing has been reloaded. Remove the link
(`sudo rm /etc/nginx/sites-enabled/go.krish.codes`) and the other sites keep running unchanged.

## 6. HTTPS with certbot

Only after step 0 shows the DNS record:

**[changes the server]**

```bash
sudo certbot --nginx -d go.krish.codes --redirect
sudo nginx -t
sudo certbot certificates | grep -A3 go.krish.codes
```

certbot runs its own `nginx -t` before it reloads nginx. It adds the `listen 443 ssl` server and
the HTTP→HTTPS redirect to this one site file. Renewal is the existing `certbot.timer`.

From the PC:

```powershell
curl.exe -fsS https://go.krish.codes/healthz
curl.exe -sI https://go.krish.codes/make
```

Then open <https://go.krish.codes/make>, make a link, open it, and check `/admin`.

The admin cookie is Secure, so signing in only works over https, that is, after this step.

## 7. Backups

**[changes the server]**

```bash
sudo systemctl enable --now shortener-backup.timer
systemctl list-timers shortener-backup.timer --no-pager
sudo systemctl start shortener-backup          # one backup now
journalctl -u shortener-backup -n 5 --no-pager
sudo ls -l /var/lib/shortener/backups
```

### Test the restore once, without touching production

This copies the newest backup into a separate folder and runs a second, temporary instance on
port 8013 against it:

```bash
B=$(sudo ls -1 /var/lib/shortener/backups | grep -E '^shortener-.*\.db$' | tail -1); echo $B
sudo -u shortener mkdir /var/lib/shortener/restore-test
sudo -u shortener cp /var/lib/shortener/backups/$B /var/lib/shortener/restore-test/shortener.db
sudo -u shortener /opt/shortener/shortener serve -addr 127.0.0.1:8013 -db /var/lib/shortener/restore-test/shortener.db &
sleep 2
curl -fsS http://127.0.0.1:8013/healthz; echo
curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' http://127.0.0.1:8013/<a code you made>
sudo pkill -f -- '-addr 127.0.0.1:8013'
sudo rm -r /var/lib/shortener/restore-test
```

### Restore for real (only when needed)

```bash
sudo systemctl stop shortener
sudo -u shortener /opt/shortener/shortener backup -keep-days 14      # a copy of the current state, just in case
sudo -u shortener rm -f /var/lib/shortener/shortener.db-wal /var/lib/shortener/shortener.db-shm
sudo -u shortener cp /var/lib/shortener/backups/shortener-YYYYMMDDTHHMMSSZ.db /var/lib/shortener/shortener.db
sudo systemctl start shortener
curl -fsS http://127.0.0.1:8003/healthz; echo
```

The `-wal` and `-shm` files must go. They belong to the old database, and SQLite would apply
them to the restored one. Never copy the live `shortener.db` by hand while the service runs:
recent writes may still be in the WAL. `shortener backup` (`VACUUM INTO`) is the safe way.

What a backup contains: links, clicks, the two bcrypt hashes and the hashes of the session
tokens. There are no passwords and no usable tokens, but keep backups private anyway.

### Optional: a copy off the server

The backups above live on the same disk as the database. If the VM is lost, they are lost too.
Both Cloudflare R2 and Oracle Object Storage accept S3-style uploads, so one tool covers both:
**rclone**. Nothing here is installed by the steps above.

1. Make a bucket and an access key that can write only to that bucket:
   - **Cloudflare R2:** R2 → Create bucket (e.g. `krish-backups`) → Manage R2 API tokens →
     *Object Read & Write*, limited to that bucket. Endpoint:
     `https://<account-id>.r2.cloudflarestorage.com`.
   - **Oracle Object Storage:** create a bucket. Then Profile → *Customer secret keys* →
     Generate. Endpoint: `https://<namespace>.compat.objectstorage.<region>.oraclecloud.com`.
     The free tier includes 20 GB.
2. On oracle1: `sudo apt-get install -y rclone`. Write `/etc/shortener/rclone.conf` with
   `sudo install -d -m 750 -o root -g shortener /etc/shortener`, then create the file with
   mode 640 and owner `root:shortener`:

   ```ini
   [offsite]
   type = s3
   provider = Other
   access_key_id = <key id>
   secret_access_key = <secret>
   endpoint = <endpoint from step 1>
   region = auto
   no_check_bucket = true
   ```

3. `/etc/systemd/system/shortener-offsite.service`:

   ```ini
   [Unit]
   Description=Copy URL shortener backups off the server
   After=shortener-backup.service

   [Service]
   Type=oneshot
   User=shortener
   Group=shortener
   ExecStart=/usr/bin/rclone --config /etc/shortener/rclone.conf copy /var/lib/shortener/backups offsite:krish-backups/shortener --max-age 3d
   ProtectSystem=strict
   ProtectHome=yes
   PrivateTmp=yes
   NoNewPrivileges=yes
   ReadOnlyPaths=/var/lib/shortener
   ```

   Then run it after every backup: add `ExecStartPost=+/usr/bin/systemctl start --no-block shortener-offsite.service`
   to `shortener-backup.service`, or give it its own timer an hour later. Set a lifecycle rule on
   the bucket (e.g. delete after 30 days), so the remote copies are pruned too.

---

## 8. Measure memory under load

`MemoryMax=64M` is the hard limit and `GOMEMLIMIT=48MiB` is the Go runtime's target. On the PC,
with a test database:
- **idle:** about 10 MiB working set
- **20 redirect workers and 4 wrong-password login workers:** peak 27 MiB
- **Go heap:** never above 3 MB

The figure that counts is the one on oracle1. Build the load generator on the PC:

```powershell
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -trimpath -ldflags '-s -w' -o bin/loadgen ./tools/loadgen
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
scp bin/loadgen oracle:loadgen
```

On oracle1, in two terminals:

```bash
# terminal 1: memory every second (the cgroup files, kernel 6.8 has memory.peak)
CG=/sys/fs/cgroup/system.slice/shortener.service
while sleep 1; do echo "$(date +%T) current=$(( $(cat $CG/memory.current)/1048576 ))MiB peak=$(( $(cat $CG/memory.peak)/1048576 ))MiB swap=$(( $(cat $CG/memory.swap.current)/1048576 ))MiB"; done

# terminal 2: 2 minutes of load, straight to 127.0.0.1:8003 (past nginx, so the rate limits don't hide it)
./loadgen -base http://127.0.0.1:8003 -origin https://go.krish.codes -make 20 -duration 120s -workers 40 -logins 8
```

`-make 20` first creates 20 test links (it asks for the make password) and prints their codes.
Delete them in `/admin` afterwards. Also check `sudo grep -i oom /var/log/kern.log` and
`systemctl show shortener -p NRestarts`.

Afterwards: `rm ~/loadgen`.

If `memory.peak` gets close to 64 MiB, or `NRestarts` rises, I'll report the figures and a new
limit (peak plus about 50%). Note that swap use is not limited, so the cgroup may swap rather than
be killed. `memory.swap.current` shows if that happens.

Also measured: one bcrypt check at cost 11 takes about 330 ms on the PC. On the micro VM it will
be slower. If a login takes over about 1 s there, `-bcrypt-cost 10` is the fallback. Each hash
stores its own cost, so changing it later is safe.

---

## Updates (after the first install)

Commit and push to GitHub first. Then, from the PC:

```powershell
cd D:\Personal\url_shortener
.\deploy\deploy.ps1          # deploy the newest commit on GitHub main
.\deploy\deploy.ps1 -Check   # only show what runs and what is newest
.\deploy\deploy.ps1 -Force   # deploy even if the VM already runs the newest commit
```

Like `server2\update.ps1`, it builds from its own clean clone of
`https://github.com/Krish2005tech/Url-Shortener.git` (branch `main`) in `deploy\.build\`, which
git ignores. Unpushed commits and uncommitted changes in your working folder are never deployed.
The script warns when there are any. The version is `<date>-<commit>`, so `-Check` can compare
what runs with the newest commit, and it does nothing when they match.

Steps on the PC:
- clone or `git pull --ff-only`
- `npm ci` and `npm run build`
- `go vet` and `go test`; if they fail, nothing is uploaded
- build the Linux binary
- upload it with `scp`

What it does on oracle1:
- checks the SHA-256 of the upload
- makes a backup with the **old** program
- keeps `/opt/shortener/shortener.old`
- swaps in the new program and restarts
- waits up to 20 s for `/healthz`
- if that fails: shows the log, puts the old program back and restarts it

It never copies, replaces or deletes the database, and never touches nginx or the systemd files.

**Rolling back across a database migration:** a program refuses to start on a database whose
schema is newer than it knows. If a new version applied a migration and must be undone, use the
restore steps with the backup that `deploy.ps1` made just before the update. The only migration
so far is `0001`.

If the systemd or nginx files change, copy them by hand as in steps 2 and 5. Each time:
`sudo systemctl daemon-reload` for systemd, and `sudo nginx -t && sudo systemctl reload nginx`
for nginx.

---

## Removing it completely

**[changes the server]** It goes in reverse, and the backups go last, on purpose:

```bash
sudo systemctl disable --now shortener-backup.timer shortener
sudo rm /etc/nginx/sites-enabled/go.krish.codes
sudo nginx -t && sudo systemctl reload nginx
sudo certbot delete --cert-name go.krish.codes
sudo rm /etc/systemd/system/shortener.service /etc/systemd/system/shortener-backup.service /etc/systemd/system/shortener-backup.timer
sudo systemctl daemon-reload
sudo rm -r /opt/shortener
# Data and backups, only once you no longer want them:
# sudo rm -r /var/lib/shortener && sudo userdel shortener
```

---

## Changelog entry to add after the deploy

Not written yet: `D:\oracle` stays untouched until you decide where it goes (oracle1 has no
changelog file yet). In the style of `server2\changelog.md`, with the real figures filled in
after phase 4:

```markdown
## <date>

- **Deploy:** URL shortener `<version>` at `https://go.krish.codes`: Go binary `/opt/shortener/shortener` on `127.0.0.1:8003`, user `shortener`, data in `/var/lib/shortener`. New nginx site `go.krish.codes` with `limit_req` on `/api/make` and `/api/admin/login`. Certificate from certbot.
- Added `shortener-backup.timer`: daily backup at 03:30, 14 days kept. Restore tested once on a copy.
- Load test: <requests> redirects in <seconds> s, memory peak <n> MiB (limit 64 MiB).
- Set the make and admin passwords.
```
