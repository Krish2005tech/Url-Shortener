# Tests and builds the shortener here, puts it on oracle1 and restarts it.
#   .\deploy\deploy.ps1           test, build, upload, restart
#   .\deploy\deploy.ps1 -Check    only show which version runs on the VM, change nothing
# If tests fail, nothing is deployed. If the new version doesn't answer, the old one is put back.
# The database is never copied or replaced: only the program changes.
# The first install (user, folders, nginx, systemd) is done by hand, see HOW_TO_DEPLOY.md.
param(
    [string]$Vm = 'oracle',
    [switch]$Check
)
$ErrorActionPreference = 'Stop'
$root   = Split-Path $PSScriptRoot -Parent
$public = 'https://go.krish.codes/healthz'

function Assert-Ok($what) { if ($LASTEXITCODE -ne 0) { throw "$what failed. See the message above." } }

if ($Check) {
    $running = ssh -n -o ConnectTimeout=15 $Vm '/opt/shortener/shortener version'
    Assert-Ok 'Reading the version on the VM'
    Write-Host "running: $running"
    exit 0
}

# What gets built: commit (if there is one) plus "-dirty" when files are not committed yet.
# 'Continue' here: PowerShell 5 turns git's stderr into a terminating error under 'Stop'.
$ErrorActionPreference = 'Continue'
$rev = git -C $root rev-parse --short HEAD 2>$null
if ($LASTEXITCODE -ne 0 -or -not $rev) { $rev = 'nocommit' }
if (git -C $root status --porcelain 2>$null) { $rev = "$rev-dirty" }
$ErrorActionPreference = 'Stop'
$version = "$(Get-Date -Format 'yyyyMMdd.HHmm')-$rev"

Push-Location $root
try {
    Write-Host '== 1/5 Building the pages ==' -ForegroundColor Cyan
    Push-Location web
    try {
        npm ci --no-audit --no-fund
        Assert-Ok 'npm ci'
        npm run build
        Assert-Ok 'npm run build'
    } finally { Pop-Location }

    Write-Host '== 2/5 Testing ==' -ForegroundColor Cyan
    go vet ./...
    Assert-Ok 'go vet'
    go test ./...
    Assert-Ok 'go test'

    Write-Host "== 3/5 Building $version and copying ==" -ForegroundColor Cyan
    $env:GOOS = 'linux'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o bin/shortener .
    Assert-Ok 'go build'
    $hash = (Get-FileHash bin/shortener -Algorithm SHA256).Hash.ToLower()
    scp bin/shortener "${Vm}:shortener.new"
    Assert-Ok 'scp'
} finally {
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}

Write-Host '== 4/5 Installing and restarting ==' -ForegroundColor Cyan
# Only single quotes in here: PowerShell 5 loses double quotes when it calls ssh.
$remote = @'
set -e
echo 'HASH  shortener.new' | sha256sum -c --quiet
S=/opt/shortener/shortener
if ! sudo test -x $S; then
  echo 'The shortener is not installed yet. Do the first install from HOW_TO_DEPLOY.md.'
  rm -f shortener.new
  exit 1
fi
healthy() {
  for i in $(seq 1 20); do
    curl -fsS --max-time 3 http://127.0.0.1:8003/healthz 2>/dev/null && echo && return 0
    sleep 1
  done
  return 1
}
restart() {   # reset-failed: after several crashes systemd would refuse to start it again
  sudo systemctl stop shortener || true
  sudo systemctl reset-failed shortener 2>/dev/null || true
  sudo systemctl start shortener || true
}
# A copy of the database from before the update, in case a new migration has to be undone.
sudo -u shortener $S backup -keep-days 14
echo old: $($S version)
sudo cp -p $S $S.old
sudo install -o root -g root -m 755 shortener.new $S.next
sudo mv $S.next $S
rm shortener.new
restart
if healthy; then echo new: $($S version); exit 0; fi
echo 'The new version does not answer. Its log:'
sudo journalctl -u shortener -n 25 --no-pager
echo 'Putting the old version back...'
sudo cp -p $S.old $S.next
sudo mv $S.next $S
restart
if healthy; then echo 'The old version is running again.'; else echo 'THE OLD VERSION DOES NOT ANSWER EITHER. If the new version changed the database, restore the backup made above (HOW_TO_DEPLOY.md).'; fi
exit 1
'@
ssh -n $Vm $remote.Replace('HASH', $hash).Replace("`r", '')
Assert-Ok 'The update'

Write-Host '== 5/5 Checking from here ==' -ForegroundColor Cyan
curl.exe -fsS -m 15 $public
if ($LASTEXITCODE -ne 0) { Write-Warning "Running on the VM, but $public does not answer from here." }
Write-Host "`nDone. $version is running." -ForegroundColor Green
