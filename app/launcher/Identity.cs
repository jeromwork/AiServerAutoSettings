using System;
using System.Collections.Generic;
using System.IO;

namespace RemoteAgents.Launcher
{
    // Build identity is immutable. Config and inherited RA_INSTANCE cannot select another product.
    internal sealed class InstanceIdentity
    {
        internal readonly bool IsTest;
        internal readonly string Name, ExeName, AdapterPrefix, ServiceName, PipeName, EventPipeName,
            VpnAdapter, LanAdapter, TunAdapter, TransportTaskPrefix, RunKey, EnvironmentMutexPrefix,
            ConfigMutexPrefix, WizardMutexPrefix, LogMutexPrefix, PasswordPipePrefix,
            TransportMutexPrefix, HelperSocksMutexPrefix, UpdateNowEvent, RemoteDir, ReleaseTag, DiskHomeName;
        internal const string VpnHost = @"Global\RemoteAgents-VpnHost";
        internal bool DiskEnabled { get { return !IsTest; } }
        internal bool BridgeEnabled { get { return !IsTest; } }
        internal bool HappierEnabled { get { return !IsTest; } }
        internal bool LanEnabled { get { return !IsTest; } }
        internal InstanceIdentity(bool test)
        {
            IsTest = test;
            Name = test ? "RemoteAgentsTest" : "RemoteAgents";
            ExeName = Name + ".exe";
            AdapterPrefix = test ? "RATest-" : "RemoteAgents-";
            ServiceName = PipeName = Name + "Net"; EventPipeName = PipeName + ".events";
            VpnAdapter = AdapterPrefix + "VPN"; LanAdapter = AdapterPrefix + "LAN"; TunAdapter = AdapterPrefix + "TUN";
            TransportTaskPrefix = TunAdapter + "-"; RunKey = Name;
            EnvironmentMutexPrefix = "Global\\" + Name + ".Environment.";
            ConfigMutexPrefix = "Global\\" + Name + "Config-";
            WizardMutexPrefix = "Global\\" + Name + ".Wizard.";
            LogMutexPrefix = "Local\\" + Name + "-log-";
            PasswordPipePrefix = Name + ".Password.";
            TransportMutexPrefix = "Global\\" + Name + "Transport-";
            HelperSocksMutexPrefix = "Global\\" + Name + "HelperSocks-";
            UpdateNowEvent = "Local\\" + Name + ".UpdateNow";
            RemoteDir = "~/.local/share/remote-agents/" + (test ? "dist-test" : "dist");
            ReleaseTag = test ? "test-latest" : "main-latest";
            DiskHomeName = test ? "RemoteAgentsTestDisk" : "RemoteDisk";
        }
        internal string DefaultHome { get { return Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), Name); } }
        internal string HelperInstallDirectory { get { return Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.ProgramFiles), Name, "Helper"); } }
        internal string HelperDataDirectory { get { return Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.CommonApplicationData), Name, "Helper"); } }
        internal string ChannelSshAddress { get { return IsTest ? "127.0.0.3" : "127.0.0.2"; } }
        internal Dictionary<string, int> Ports { get { return new Dictionary<string, int> {
            { "sshPort", 2222 + Offset }, { "channelSocksPort", 2223 + Offset }, { "syncPort", 22001 + Offset },
            { "lanProxyPort", 17880 + Offset }, { "vpnInPort", 17881 + Offset }, { "probePortBase", 26000 + Offset },
            { "socksPortBase", 28000 + Offset }, { "apiPort", 29090 + Offset } }; } }
        int Offset { get { return IsTest ? 100 : 0; } }
        internal bool AllowsComponent(string name)
        { return !IsTest || name != "disk" && name != "control" && name != "bridge" && name != "happier" && name != "lan"; }
        internal bool AllowsSection(string section)
        { return !IsTest || section != "disk" && section != "bridge" && section != "account" && section != "lan"; }
        internal void ValidateProduct(Dictionary<string, object> manifest)
        {
            // Legacy Main manifests omitted product. Test must always identify itself explicitly.
            if (manifest.ContainsKey("product") ? Json.Str(manifest, "product") != Name : IsTest)
                throw new InvalidDataException("product-mismatch");
        }
        internal void ValidateHome(string home)
        {
            if (!IsTest) return;
            string path = Path.GetFullPath(home).TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar);
            foreach (string root in new[] { Identity.Main.DefaultHome, Identity.Main.HelperInstallDirectory, Identity.Main.HelperDataDirectory,
                Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), Identity.Main.DiskHomeName) }) {
                string reserved = Path.GetFullPath(root).TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar);
                if (path.Equals(reserved, StringComparison.OrdinalIgnoreCase) || path.StartsWith(reserved + Path.DirectorySeparatorChar, StringComparison.OrdinalIgnoreCase))
                    throw new InvalidDataException("Test cannot use Main home");
            }
        }
        // Main must not construct Configuration: its constructor locks and may write defaults.
        internal Dictionary<string, string> TransportEnvironment(Func<Dictionary<string, object>> readConfig)
        { return TransportEnvironment(IsTest ? readConfig() : new Dictionary<string, object>()); }
        // Only Test forwards config.json transport.diag. Inherited diagnostics never select a mode.
        internal Dictionary<string, string> TransportEnvironment(Dictionary<string, object> config)
        {
            object diag;
            var transport = Json.Map(Json.Get(config, "transport"));
            string value = IsTest && transport.TryGetValue("diag", out diag) ? diag as string : null;
            return new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase) {
                { "RA_INSTANCE", IsTest ? "Test" : "Main" }, { "RA_TRANSPORT_DIAG", string.IsNullOrWhiteSpace(value) || value.IndexOf('\0') >= 0 ? null : value }
            };
        }
        internal string LogDevice(string configured) { return IsTest ? "Ноут-TEST" : configured; }
    }
    internal static class Identity
    {
        internal static readonly InstanceIdentity Main = new InstanceIdentity(false), Test = new InstanceIdentity(true);
#if INSTANCE_TEST
        internal static readonly InstanceIdentity Current = Test;
#else
        internal static readonly InstanceIdentity Current = Main;
#endif
        internal static void ConfigureEnvironment()
        {
            Environment.SetEnvironmentVariable("RA_INSTANCE", Current.IsTest ? "Test" : "Main");
            Environment.SetEnvironmentVariable("RA_TRANSPORT_DIAG", null);
        }
    }
}
