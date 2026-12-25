# Puts the newest code from GitHub (branch main) on oracle1 and restarts the shortener.
#   .\deploy\deploy.ps1           test, build, upload, restart
#   .\deploy\deploy.ps1 -Check    only show what runs and what is newest, change nothing
#   .\deploy\deploy.ps1 -Force    deploy even if the VM already runs the newest commit
# It builds from its own clean copy of GitHub, so unpushed or uncommitted work is never deployed.
# If tests fail, nothing is deployed. If the new version doesn't answer, the old one is put back.
# The database is never copied or replaced: only the program changes.
# The first install (user, folders, nginx, systemd) is done by hand, see HOW_TO_DEPLOY.md.
param(
    [string]$Vm = 'oracle',
    [switch]$Check,
    [switch]$Force
)
$ErrorActionPreference = 'Stop'
$repo   = 'https://github.com/Krish2005tech/Url-Shortener.git'
$branch = 'main'
$local  = Split-Path $PSScriptRoot -Parent                    # your working folder: only read
$src    = Join-Path $PSScriptRoot '.build\Url-Shortener'      # own clean copy of GitHub
$public = 'https://go.krish.codes/healthz'

# Runs git without letting PowerShell 5 turn its stderr into a terminating error.
function Invoke-Git {
    $ErrorActionPreference = 'Continue'
    git @args 2>$null
}

# Runs a program and judges it only by its exit code. Under 'Stop', PowerShell 5 would treat
# normal progress messages on stderr ("Cloning into...") as a failure when output is redirected.
function Invoke-Native([string]$what, [scriptblock]$cmd) {
    $ErrorActionPreference = 'Continue'
    & $cmd
    if ($LASTEXITCODE -ne 0) { throw "$what failed. See the message above." }
}

$line = Invoke-Native 'Reading the GitHub repo' { git ls-remote $repo "refs/heads/$branch" }
if (-not $line) { throw "GitHub has no branch $branch" }
$newest = ($line -split '\s')[0]

# The version string is "<date>-<commit>", so the commit tells what really runs.
$found = Invoke-Native "Reaching $Vm" { ssh -n -o ConnectTimeout=15 $Vm '/opt/shortener/shortener version 2>/dev/null || true' }
$running = if ("$found" -match '-([0-9a-f]{7,40})\b') { $Matches[1] } else { '' }
$upToDate = $running -and $newest.StartsWith($running)
if ($upToDate) { Write-Host "up to date: $($newest.Substring(0, 7))" }
else { Write-Host "running: $(if ($running) { $running } else { 'unknown' }), newest: $($newest.Substring(0, 7))" }

# Say clearly when the local folder holds work that GitHub does not have.
$dirty = Invoke-Git -C $local status --porcelain
$ahead = Invoke-Git -C $local rev-list --count "origin/$branch..HEAD"
if ($dirty) { Write-Warning 'The local folder has uncommitted changes. They are NOT deployed.' }
if ($ahead -and [int]$ahead -gt 0) { Write-Warning "The local folder has $ahead commit(s) not pushed to GitHub. They are NOT deployed." }

if ($Check -or ($upToDate -and -not $Force)) { exit 0 }

Write-Host '== 1/5 Getting the newest code ==' -ForegroundColor Cyan
if (Test-Path $src) { Invoke-Native 'git pull' { git -C $src pull --ff-only } }
else { Invoke-Native 'git clone' { git clone --branch $branch $repo $src } }
Invoke-Native 'git log' { git -C $src log --oneline -1 }
$rev = (Invoke-Native 'git rev-parse' { git -C $src rev-parse --short=7 HEAD }).Trim()
$version = "$(Get-Date -Format 'yyyyMMdd.HHmm')-$rev"

Push-Location $src
try {
    Write-Host '== 2/5 Building the pages and testing ==' -ForegroundColor Cyan
    Push-Location web
    try {
        Invoke-Native 'npm ci' { npm ci --no-audit --no-fund }
        Invoke-Native 'npm run build' { npm run build }
    } finally { Pop-Location }
    Invoke-Native 'go vet' { go vet ./... }
    Invoke-Native 'go test' { go test ./... }

    Write-Host "== 3/5 Building $version and copying ==" -ForegroundColor Cyan
    $env:GOOS = 'linux'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    Invoke-Native 'go build' { go build -trimpath -ldflags "-s -w -X main.version=$version" -o bin/shortener . }
    $hash = (Get-FileHash bin/shortener -Algorithm SHA256).Hash.ToLower()
    Invoke-Native 'scp' { scp bin/shortener "${Vm}:shortener.new" }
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
Invoke-Native 'The update' { ssh -n $Vm $remote.Replace('HASH', $hash).Replace("`r", '') }

Write-Host '== 5/5 Checking from here ==' -ForegroundColor Cyan
try { Invoke-Native 'curl' { curl.exe -fsS -m 15 $public } } catch {
    Write-Warning "Running on the VM, but $public does not answer from here."
}
Write-Host "`nDone. $version is running." -ForegroundColor Green
