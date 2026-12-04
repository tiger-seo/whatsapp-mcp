$ErrorActionPreference = 'Stop'

if ($env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
    throw 'The NTFS fixture requires a disposable GitHub-hosted runner.'
}

function Invoke-CacheTests($pattern, $packages, $required) {
    $lines = go test -count=1 -timeout 5m -v -run $pattern @packages
    $code = $LASTEXITCODE
    $lines
    if ($code -ne 0) { throw "go test exited $code" }
    foreach ($name in $required) {
        if (-not ($lines -match "^\s*--- PASS: $([regex]::Escape($name)) \(")) {
            throw "Missing passing native evidence for $name"
        }
    }
}

$drive = [IO.DriveInfo]::new($env:SystemDrive + '\')
if ($drive.DriveFormat -ne 'NTFS') { throw 'The system volume must be NTFS for the cache fixtures.' }
$env:TMP = $env:TEMP = Join-Path $drive.RootDirectory.FullName "wa-cache-$env:GITHUB_RUN_ID-$env:GITHUB_RUN_ATTEMPT"
[void][IO.Directory]::CreateDirectory($env:TEMP)
"cache test temp=$env:TEMP filesystem=$($drive.DriveFormat)"

"commit=$(git rev-parse HEAD) date=$([DateTime]::UtcNow.ToString('o')) go=$(go version)"
$points = 'before-reserve', 'reserved', 'unmarked-row', 'staged', 'verified', 'renamed', 'committed', 'recovery-removed', 'recovery-committed'
$required = @('TestCacheNTFSObjectLifecycle', 'TestCacheWindowsRefusals', 'TestCacheWindowsCreatedACL',
    'TestDownloadCacheJournalProcessReplay', 'TestDownloadCacheJournalDeadlineHoldsSlot', 'TestDownloadCacheWithPinnedWAL')
$required += $points | ForEach-Object { "TestDownloadCacheJournalProcessReplay/$_" }
Invoke-CacheTests '^(TestCache|TestDownloadCache)' @('./internal/private', './internal/media') $required

$scratch = [IO.Directory]::CreateTempSubdirectory('wa-cache-foundation-').FullName
$image = Join-Path $scratch 'cache.vhd'
$user = 'wa-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$account = $null
$mounted = $false
try {
    $password = [guid]::NewGuid().ToString('N') + 'Zz!9'
    "::add-mask::$password"
    $account = New-LocalUser -Name $user -Password (ConvertTo-SecureString $password -AsPlainText -Force)
    $users = Get-LocalGroup -SID 'S-1-5-32-545'
    if (-not (Get-LocalGroupMember -Group $users | Where-Object { $_.SID -eq $account.SID })) {
        Add-LocalGroupMember -Group $users -Member $account
    }
    $env:WA_CACHE_TEST_USER = $user
    $env:WA_CACHE_TEST_PASSWORD = $password
    Invoke-CacheTests '^TestCacheWindowsDeniesUnrelatedIdentity$' @('./internal/private') @('TestCacheWindowsDeniesUnrelatedIdentity')
    Remove-Item Env:WA_CACHE_TEST_PASSWORD, Env:WA_CACHE_TEST_USER

    $commands = Join-Path $scratch 'diskpart.txt'
    [IO.File]::WriteAllText($commands, "create vdisk file=`"$image`" maximum=256 type=expandable`r`n")
    diskpart /s $commands
    if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $image -PathType Leaf)) {
        throw 'DiskPart did not create the test image.'
    }
    $diskImage = Mount-DiskImage -ImagePath $image -PassThru
    $mounted = $true
    $disk = @($diskImage | Get-Disk)
    if ($disk.Count -ne 1 -or $disk[0].PartitionStyle -ne 'RAW' -or $disk[0].Size -gt 256MB) {
        throw 'Refusing to format anything other than the new disposable image.'
    }
    $partition = $disk[0] | Initialize-Disk -PartitionStyle MBR -PassThru |
        New-Partition -UseMaximumSize -AssignDriveLetter
    $volume = $partition | Format-Volume -FileSystem NTFS -NewFileSystemLabel CacheEvidence -Confirm:$false
    $volume | Format-List FileSystem, Size, SizeRemaining
    if (-not $volume.DriveLetter -or $volume.SizeRemaining -le 8MB) { throw 'Invalid NTFS fixture.' }
    $root = "$($volume.DriveLetter):\"
    fsutil file createnew (Join-Path $root 'fill.bin') ($volume.SizeRemaining - 8MB)
    if ($LASTEXITCODE -ne 0) { throw 'Could not fill the disposable image.' }
    $env:WA_CACHE_DISKFULL_PARENT = $root
    Invoke-CacheTests '^TestDownloadCacheRealDiskFull$' @('./internal/media') @('TestDownloadCacheRealDiskFull')
} finally {
    Remove-Item Env:WA_CACHE_TEST_PASSWORD, Env:WA_CACHE_TEST_USER, Env:WA_CACHE_DISKFULL_PARENT -ErrorAction SilentlyContinue
    try {
        if ($account) { Remove-LocalUser -SID $account.SID }
    } finally {
        if ($mounted) { Dismount-DiskImage -ImagePath $image }
        Remove-Item -LiteralPath $scratch -Recurse -Force
    }
}
