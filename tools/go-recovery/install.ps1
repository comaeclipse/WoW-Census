# Install for the signed-in operator who owns the private forward and WSL distro.
$ErrorActionPreference = 'Stop'
$root = 'C:\WoWCensusBackups\Go16'
$runner = Join-Path $PSScriptRoot 'backup.py'
$python = (Get-Command python.exe).Source
$account = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$task = 'WoWCensus Go PG16 verified backup'
if (-not (Test-Path -LiteralPath "$root\local-v2.key")) { throw 'Initialize the private recovery workspace first' }
if (Get-ScheduledTask -TaskName $task -ErrorAction SilentlyContinue) { throw 'Review existing task before replacing it' }
$action = New-ScheduledTaskAction -Execute $python -Argument ('-E -s -u "' + $runner + '"') -WorkingDirectory $root
$trigger = New-ScheduledTaskTrigger -Daily -At '02:15'
$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Hours 12)
$principal = New-ScheduledTaskPrincipal -UserId $account -LogonType Interactive -RunLevel Limited
Register-ScheduledTask -TaskName $task -Description 'Go PG16 cluster and tablespace, throttled, verified by private restore' -Principal $principal -Action $action -Trigger $trigger -Settings $settings
Get-ScheduledTaskInfo -TaskName $task | Select-Object TaskName,NextRunTime,LastTaskResult
