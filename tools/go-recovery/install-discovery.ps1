# Use the same signed-in operator and PC as the verified daily backup.
$ErrorActionPreference = 'Stop'
$root = 'C:\WoWCensusBackups\Go16'
$backup = Get-ScheduledTask -TaskName 'WoWCensus Go PG16 verified backup'
$account = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$task = 'WoWCensus daily discovery'
if ($backup.State -eq 'Disabled') { throw 'The backup schedule is disabled' }
if (Get-ScheduledTask -TaskName $task -ErrorAction SilentlyContinue) { throw 'Discovery already installed' }
$runner = Join-Path $PSScriptRoot 'discovery.py'
if (-not (Test-Path -LiteralPath $runner)) { throw 'Missing discovery runner' }
$action = New-ScheduledTaskAction -Execute (Get-Command python.exe).Source -Argument ('-E -s -u "' + $runner + '"') -WorkingDirectory $root
$trigger = New-ScheduledTaskTrigger -Daily -At '04:45'
$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Hours 10)
$principal = New-ScheduledTaskPrincipal -UserId $account -LogonType Interactive -RunLevel Limited
Register-ScheduledTask -TaskName $task -Description 'Count daily discovered characters on the PC from the verified Go backup' -Action $action -Trigger $trigger -Settings $settings -Principal $principal
Get-ScheduledTaskInfo -TaskName $task | Select-Object TaskName,NextRunTime,LastTaskResult
