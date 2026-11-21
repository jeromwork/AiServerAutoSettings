#requires -Version 5.1
[CmdletBinding()]
param([Alias('Home')][string]$LauncherHome,[ValidateSet('Bootstrap','ConfigSync','RetireConfigSync','ServerHealth','ServerApply','Server','Lan','LanRemove','NetStatus','AdminProbe','Proxy','Skip','Catalog','Connection','DiskNavPane','Disk','AccountList','Account','ResumeAccount','Operation','Bridge','Vpn','Inspect','Activate','RollbackNetwork','RollbackBridge')][string]$Action,[string]$RequestFile,[string]$Session,[string]$ProgressFile,[ValidateSet('Main','Test')][string]$Instance=$env:RA_INSTANCE)
if($Instance){$env:RA_INSTANCE=$Instance}
# AppLocker/WDAC put PowerShell into ConstrainedLanguage: Add-Type and .NET calls of the core fail with cryptic errors.
if($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage'){@{ok=$false;reason='PowerShell на этом компьютере в ограниченном режиме (политика AppLocker/WDAC организации): RemoteAgents не может работать. Администратору: разрешите сценарии из папки %LOCALAPPDATA%\RemoteAgents'}|ConvertTo-Json -Compress;exit 1}
$ErrorActionPreference='Stop'
$env:REMOTEAGENTS_WIZARD_SESSION=$(if($Action -in @('ServerApply','Proxy','Lan','LanRemove','AdminProbe')){'0'}else{'1'})
# Machine-readable JSON must preserve filenames on non-Russian Windows too.
[Console]::OutputEncoding=New-Object Text.UTF8Encoding($false)
$wizardRootInput=$LauncherHome;$wizardProgressInput=$ProgressFile
. (Join-Path $PSScriptRoot 'Wizard.Common.ps1')
# Dot-sourced libraries share this scope; retain our CLI input.
$script:WizardProgressFile=$wizardProgressInput
$env:REMOTEAGENTS_WIZARD_PROGRESS=$wizardProgressInput
$root=Get-TransportHome $wizardRootInput;$bundle=Split-Path $PSScriptRoot -Parent
if($root -ine (Get-TransportHome (Join-Path $env:LOCALAPPDATA (Get-TransportIdentity).Name))){throw 'Настройка компьютера разрешена только в основном Home'}
try{
    if((Get-TransportIdentity).IsTest -and $Action -in @('Bridge','RollbackBridge','Disk','DiskNavPane','Account','AccountList','ResumeAccount','Lan','LanRemove')){throw 'Компонент отключён в тестовой сборке'}
    if($Action -eq 'RollbackNetwork'){Invoke-WizardAction $root $Action $null {Undo-WizardNetwork $root $Session};return}
    if($Action -eq 'RollbackBridge'){Invoke-WizardAction $root $Action $null {Undo-WizardBridge $root $Session};return}
    $request=[pscustomobject]@{};if($RequestFile){$request=Read-TransportJson $RequestFile}
    Write-SetupLog $root ('wizard.'+$Action+'.start')
    $result=Invoke-WizardAction $root $Action $request {Invoke-WizardStep $root $bundle $Action $request}
    Write-SetupLog $root ('wizard.'+$Action+'.complete')
    @{ok=$true;result=$result}|ConvertTo-Json -Depth 40 -Compress
}catch{
    $detail=Protect-DiskFailureText ([string]$_.Exception.Message)
    Write-SetupLog $root ('wizard.'+$Action+'.failed') $detail
    @{ok=$false;reason=$detail;remedy=(Get-InstallFailureRemedy $detail)}|ConvertTo-Json -Compress
    exit 1
}
