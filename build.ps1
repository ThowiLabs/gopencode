# Build gopencode, optionally with a per-employee custom prompt
# embedded in the binary (see "Custom prompt builds" in README.md).
#
#   .\build.ps1                            # default build, no custom prompt
#   .\build.ps1 -PromptFile prompts\ana.txt   # variant build for one employee
#   .\build.ps1 -PromptFile prompts\ana.txt -Out dist\gopencode-ana.exe
#
# The prompt file is copied over internal\tui\custom_prompt.txt
# for the build only and restored afterwards (finally), so the
# repo is left clean and a later plain build can never pick up a
# stale prompt. If custom_prompt.txt is non-empty and no
# -PromptFile was given, the script refuses to build instead of
# silently baking in whatever is there.
param(
  [string]$PromptFile = "",
  [string]$Out = "gopencode.exe"
)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$target = Join-Path $root "internal\tui\custom_prompt.txt"

$backup = $null
$promptGiven = $PromptFile -ne ""
try {
  if ($promptGiven) {
    if (-not (Test-Path -LiteralPath $PromptFile)) { throw "Prompt file not found: $PromptFile" }
    $backup = Get-Content -Raw -LiteralPath $target -ErrorAction SilentlyContinue
    Copy-Item -LiteralPath $PromptFile -Destination $target -Force
    $bytes = (Get-Item -LiteralPath $PromptFile).Length
    Write-Host "Embedded custom prompt from $PromptFile ($bytes bytes)"
  } elseif ((Test-Path -LiteralPath $target) -and (Get-Item -LiteralPath $target).Length -gt 0) {
    throw "$target is not empty but no -PromptFile was given. Restore it to empty (or build with -PromptFile <file>) and try again."
  } else {
    Write-Host "Default build (no custom prompt)"
  }
  $env:CGO_ENABLED = "0"
  go build -trimpath -ldflags="-s -w" -o $Out ./cmd/gopencode
  Write-Host "Built $Out"
} finally {
  if ($promptGiven) {
    if ($null -eq $backup) { $backup = "" }
    Set-Content -LiteralPath $target -Value $backup -NoNewline
    Write-Host "Restored internal\tui\custom_prompt.txt"
  }
}
