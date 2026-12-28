# Runs inside Windows Sandbox via <LogonCommand>.
# Dispatches the requested furnace script, captures any fatal crash, and writes done-<furnace>.json.

param(
    [Parameter(Mandatory = $true)][string]$Furnace,
    [string]$Profile = 'full',
    [string]$InDir = 'C:\bench-in',
    [string]$OutDir = 'C:\bench-out'
)

$ErrorActionPreference = 'Stop'
$transcriptPath = Join-Path $OutDir ("console-$Furnace.log")
try {
    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    Start-Transcript -Path $transcriptPath -Force | Out-Null
} catch {}

try {
    # Windows Sandbox on Win11 24H2/25H2 can flip Smart App Control from Evaluation (2)
    # to Enforced (1) once its base-image OOBE timer expires, blocking all unsigned
    # locally-built bench binaries. Disable SAC strictly inside the disposable sandbox.
    if ($env:USERNAME -eq 'WDAGUtilityAccount') {
        $ciPolicyPath = 'HKLM:\SYSTEM\CurrentControlSet\Control\CI\Policy'
        $curSac = (Get-ItemProperty -Path $ciPolicyPath -Name 'VerifiedAndReputablePolicyState' -ErrorAction SilentlyContinue).VerifiedAndReputablePolicyState
        if ($null -ne $curSac -and $curSac -ne 0) {
            Write-Host "Disabling Smart App Control inside disposable Windows Sandbox (was state=$curSac)..."
            Set-ItemProperty -Path $ciPolicyPath -Name 'VerifiedAndReputablePolicyState' -Value 0 -Type DWord -Force
            $ciTool = 'C:\Windows\System32\CiTool.exe'
            if (Test-Path -LiteralPath $ciTool) {
                & $ciTool --refresh --json 2>&1 | Out-Null
            }
        }
    }

    . (Join-Path $InDir 'scripts\common.ps1')
    Initialize-BenchContext -Furnace $Furnace -InDir $InDir -OutDir $OutDir -Profile $Profile

    $suiteScript = Join-Path $InDir ("scripts\furnace-$Furnace.ps1")
    if (-not (Test-Path -LiteralPath $suiteScript)) {
        throw "Furnace script not found: $suiteScript"
    }
    Write-Host "=== STARTING FURNACE $Furnace (Profile=$Profile) at $((Get-Date).ToString('o')) ==="
    . $suiteScript -Profile $Profile
    Invoke-GlobalRedactionAudit -CaseId "$Furnace-global-redaction-audit"
    Write-FurnaceDoneFlag -Status 'COMPLETED'
    Write-Host "=== FINISHED FURNACE $Furnace (PASS=$($script:PassCount) FAIL=$($script:FailCount) WARN=$($script:WarnCount) SKIP=$($script:SkipCount)) ==="
} catch {
    $errText = ($_ | Out-String)
    Write-Host "FATAL FURNACE ERROR: $errText"
    try {
        Set-Content -LiteralPath (Join-Path $OutDir "fatal-$Furnace.log") -Value $errText -Encoding UTF8
        Write-FurnaceDoneFlag -Status 'CRASHED' -Notes $_.Exception.Message
    } catch {}
} finally {
    try { Stop-Transcript | Out-Null } catch {}
    # Cleanly power off Windows Sandbox from inside so the host orchestrator can boot the next fresh furnace
    try { & shutdown.exe /s /t 3 /f 2>&1 | Out-Null } catch {}
}
