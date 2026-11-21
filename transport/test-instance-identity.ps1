#requires -Version 5.1
$ErrorActionPreference='Stop'
. (Join-Path $PSScriptRoot 'Transport.Common.ps1')
. (Join-Path $PSScriptRoot 'Vpn.Legacy.ps1')
. (Join-Path (Split-Path $PSScriptRoot -Parent) 'build/Wizard.Engine.ps1')
$script:checks=0
function Assert-Identity($Condition,[string]$Message){if(-not $Condition){throw $Message};$script:checks++}
$previous=$env:RA_INSTANCE;$previousDiag=$env:RA_TRANSPORT_DIAG;$previousOS=$env:OS;$previousLocal=$env:LOCALAPPDATA
$root=Join-Path ([IO.Path]::GetTempPath()) ('identity-'+[guid]::NewGuid().ToString('N'))
try{
    $env:RA_INSTANCE='Main';$main=Get-TransportIdentity;$ports=Get-TransportPortDefaults;$tasks=Get-VpnTaskNames $root
    $expected=@{sshPort=2222;channelSocksPort=2223;syncPort=22001;lanProxyPort=17880;vpnInPort=17881;probePortBase=26000;socksPortBase=28000;apiPort=29090}
    Assert-Identity ($main.Name -ceq 'RemoteAgents' -and $main.ExeName -ceq 'RemoteAgents.exe') 'Main identity'
    Assert-Identity ($ports.channelSshAddress -ceq '127.0.0.2') 'Main channel address'
    foreach($key in $expected.Keys){Assert-Identity ($ports[$key] -eq $expected[$key]) ('Main port '+$key)}
    Assert-Identity ($tasks.Worker -like 'RemoteAgents-TUN-*' -and $tasks.Rollback -like 'RemoteAgents-TUN-Rollback-*') 'Main tasks'
    $env:RA_INSTANCE='Test';$test=Get-TransportIdentity;$testPorts=Get-TransportPortDefaults;$testTasks=Get-VpnTaskNames $root
    Assert-Identity ($test.Name -ceq 'RemoteAgentsTest' -and $test.ExeName -ceq 'RemoteAgentsTest.exe') 'Test identity'
    Assert-Identity ($testPorts.channelSshAddress -ceq '127.0.0.3') 'Test channel address'
    foreach($key in $expected.Keys){Assert-Identity ($testPorts[$key] -eq $expected[$key]+100) ('Test offset '+$key);Assert-Identity ($testPorts[$key] -notin @($expected.Values)) ('no port overlap '+$key)}
    foreach($field in @('Name','ExeName','AdapterPrefix','LanAdapter','VpnAdapter','TunAdapter','TaskPrefix','PasswordPipePrefix','ConfigMutexPrefix','TransportMutexPrefix','HelperSocksMutexPrefix','LogMutexPrefix')){Assert-Identity ($main.$field -cne $test.$field) ('isolated '+$field)}
    Assert-Identity ($testTasks.Worker -like 'RATest-TUN-*' -and $testTasks.Rollback -like 'RATest-TUN-Rollback-*' -and $testTasks.Worker -ne $tasks.Worker) 'Test tasks'
    $vpn=Get-VpnOptions @{}
    Assert-Identity ($vpn.interfaceName -ceq 'RATest-TUN') 'Test legacy TUN default'
    Assert-Identity (-not (Get-TransportLocalWeb ([pscustomobject]@{happier=[pscustomobject]@{localWeb=[pscustomobject]@{enabled=$true;port=3000;serverPort=3000}}})).enabled) 'Test Happier disabled'
    Assert-Identity (-not (Get-TransportLan ([pscustomobject]@{profile=[pscustomobject]@{lan=@([pscustomobject]@{name='not parsed'})}})).enabled) 'Test LAN disabled'
    $snapshot=[pscustomobject]@{Adapters=@([pscustomobject]@{Name='RemoteAgents-TUN'},[pscustomobject]@{Name='RATest-TUN'});Processes=@();Tasks=@([pscustomobject]@{TaskName='RemoteAgents-TUN-owner'},[pscustomobject]@{TaskName='RATest-TUN-owner'})}
    $found=Find-VpnRemnants $root $snapshot
    Assert-Identity ($found.adapters.Count -eq 1 -and $found.adapters[0].Name -ceq 'RATest-TUN') 'Test cleanup leaves Main adapter'
    Assert-Identity ($found.tasks.Count -eq 1 -and $found.tasks[0].TaskName -ceq 'RATest-TUN-owner') 'Test cleanup leaves Main tasks'
    $env:RA_INSTANCE='Main';$found=Find-VpnRemnants $root $snapshot
    Assert-Identity ($found.adapters.Count -eq 1 -and $found.adapters[0].Name -ceq 'RemoteAgents-TUN') 'Main cleanup leaves Test adapter'
    Assert-Identity ($found.tasks.Count -eq 1 -and $found.tasks[0].TaskName -ceq 'RemoteAgents-TUN-owner') 'Main cleanup leaves Test tasks'
    $env:RA_TRANSPORT_DIAG='inherited'
    $config=[pscustomobject]@{transport=[pscustomobject]@{diag='no-revision,gc-collect'}}
    foreach($instance in @('Main','Test')){
        $env:RA_INSTANCE=$instance
        $variables=@(Get-TransportChildEnvironment $config)
        Assert-Identity ($variables -ccontains ('RA_INSTANCE='+$instance)) ('child identity '+$instance)
        if($instance -ceq 'Test'){Assert-Identity ($variables -ccontains 'RA_TRANSPORT_DIAG=no-revision,gc-collect') 'Test forwards diag'}
        else{Assert-Identity (-not @($variables|Where-Object {$_ -like 'RA_TRANSPORT_DIAG=*'}).Count) 'Main ignores configured and inherited diag'}
        $empty=@(Get-TransportChildEnvironment ([pscustomobject]@{}))
        Assert-Identity (-not @($empty|Where-Object {$_ -like 'RA_TRANSPORT_DIAG=*'}).Count) ('absent diag clears inherited '+$instance)
        Assert-Identity ($env:RA_TRANSPORT_DIAG -ceq 'inherited') 'child environment leaves parent unchanged'
    }
    $config.transport.diag="no-network$([char]0)RA_INSTANCE=Main"
    Assert-Identity (-not @((Get-TransportChildEnvironment $config)|Where-Object {$_ -like 'RA_TRANSPORT_DIAG=*'}).Count) 'NUL cannot inject child environment'
    # Only fakes below: inspect the WMI request without creating a Windows process or accessing a network.
    function Get-CimInstance {param($ClassName,$Filter,$ErrorAction) [pscustomobject]@{ParentProcessId=1;Name=$script:ancestorName}}
    function New-CimInstance {param($ClassName,$Property,[switch]$ClientOnly) $Property}
    function Invoke-CimMethod {param($ClassName,$MethodName,$Arguments) $script:startup=$Arguments.ProcessStartupInformation;$script:commandLine=$Arguments.CommandLine;[pscustomobject]@{ReturnValue=0;ProcessId=[int]::MaxValue}}
    function Get-TransportPowerShell {'powershell.exe'}
    [void][IO.Directory]::CreateDirectory($root)
    [IO.File]::WriteAllText((Join-Path $root 'config.json'),'{"transport":{"diag":"no-network"}}')
    $env:OS='Windows_NT'
    foreach($instance in @('Main','Test')){
        $env:RA_INSTANCE=$instance
        # Main keeps its historical broad mask, including versioned/renamed executables.
        $owners=if($instance -ceq 'Main'){
            @(@{Name='RemoteAgents.exe';Match=$true},@{Name='remoteagents-1.6.0.EXE';Match=$true},@{Name='RemoteAgentsTest-dev.exe';Match=$true},@{Name='other.exe';Match=$false})
        }else{
            @(@{Name='RemoteAgentsTest.exe';Match=$true},@{Name='remoteagentstest-dev.EXE';Match=$true},@{Name='RemoteAgents.exe';Match=$false},@{Name='RemoteAgents-dev.exe';Match=$false})
        }
        foreach($owner in $owners){
            $script:ancestorName=$owner.Name
            $daemon=Start-WizardWorkingTransport $root (Split-Path $PSScriptRoot -Parent)
            Assert-Identity (($script:commandLine.Contains('-ParentPid')) -eq $owner.Match) ('WMI owner mask '+$instance+' '+$owner.Name)
            if($owner.Match){Assert-Identity ($script:commandLine -match '-ParentPid"?\s+"?1"?(?:\s|$)') ('WMI parent PID '+$instance+' '+$owner.Name)}
            Assert-Identity ($script:startup.EnvironmentVariables -ccontains ('RA_INSTANCE='+$instance)) ('WMI instance '+$instance)
            if($instance -ceq 'Test'){Assert-Identity ($script:startup.EnvironmentVariables -ccontains 'RA_TRANSPORT_DIAG=no-network') 'WMI Test diagnostic'}
            else{Assert-Identity (-not @($script:startup.EnvironmentVariables|Where-Object {$_ -like 'RA_TRANSPORT_DIAG=*'}).Count) 'WMI Main diagnostic removed'}
            $daemon.Process.Dispose()
        }
    }
    # Evaluate only the parameter/default-home preamble; none of Vpn.Tun's Windows operations run.
    $env:LOCALAPPDATA=$root
    $preamble=([IO.File]::ReadAllText((Join-Path $PSScriptRoot 'Vpn.Tun.ps1')).TrimStart([char]0xfeff) -split [regex]::Escape(". (Join-Path `$PSScriptRoot 'Transport.Common.ps1')"))[0]
    $selectHome=[scriptblock]::Create($preamble+"`nreturn `$TransportHome")
    $env:RA_INSTANCE='Main'
    Assert-Identity ((& $selectHome -Instance Test) -ceq (Join-Path $root 'RemoteAgentsTest')) 'explicit Test selects Test default Home'
    Assert-Identity ((& $selectHome -Instance Main -Home $root) -ceq $root) 'explicit Home preserved'
    $env:RA_INSTANCE='unknown';$rejected=$false;try{$null=Get-TransportIdentity}catch{$rejected=$true};Assert-Identity $rejected 'unknown instance refused'
    Write-Output ('Identity PowerShell: PASS ('+$script:checks+' checks)')
}finally{$env:RA_INSTANCE=$previous;$env:RA_TRANSPORT_DIAG=$previousDiag;$env:OS=$previousOS;$env:LOCALAPPDATA=$previousLocal;if(Test-Path $root){Remove-Item -LiteralPath $root -Recurse -Force}}
