using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Reflection;
using System.Threading;

namespace RemoteAgents.Launcher
{
    // Only this entry point runs with -p:IdentityTests=true. No Windows, network, waits or wall clock.
    internal static class IdentityTests
    {
        static int checks;
        static void Check(bool value, string name) { if (!value) throw new Exception(name); checks++; }
        static void Mismatch(Action action, string name)
        {
            try { action(); } catch (InvalidDataException e) { Check(e.Message == "product-mismatch", name); return; }
            throw new Exception(name + ": accepted");
        }
        public static int Main()
        {
            try {
                NetHelperVersionTests.CheckSources(); checks++;
                var main = Identity.Main; var test = Identity.Test;
                var fields = new Dictionary<string, string> {
                    { "Name", "RemoteAgents" }, { "ExeName", "RemoteAgents.exe" }, { "AdapterPrefix", "RemoteAgents-" },
                    { "ServiceName", "RemoteAgents" + "Net" }, { "PipeName", "RemoteAgents" + "Net" }, { "EventPipeName", "RemoteAgentsNet.events" },
                    { "VpnAdapter", "RemoteAgents" + "-VPN" }, { "LanAdapter", "RemoteAgents" + "-LAN" }, { "TunAdapter", "RemoteAgents" + "-TUN" },
                    { "TransportTaskPrefix", "RemoteAgents-TUN-" }, { "RunKey", "RemoteAgents" },
                    { "EnvironmentMutexPrefix", @"Global\RemoteAgents.Environment." }, { "ConfigMutexPrefix", @"Global\RemoteAgentsConfig-" },
                    { "WizardMutexPrefix", @"Global\RemoteAgents.Wizard." }, { "LogMutexPrefix", @"Local\RemoteAgents-log-" },
                    { "PasswordPipePrefix", "RemoteAgents.Password." }, { "TransportMutexPrefix", @"Global\RemoteAgentsTransport-" },
                    { "HelperSocksMutexPrefix", @"Global\RemoteAgentsHelperSocks-" }, { "UpdateNowEvent", @"Local\RemoteAgents.UpdateNow" },
                    { "RemoteDir", "~/.local/share/remote-agents/dist" }, { "ReleaseTag", "main-latest" }, { "DiskHomeName", "RemoteDisk" }
                };
                var identityFields = typeof(InstanceIdentity).GetFields(BindingFlags.Instance | BindingFlags.NonPublic).Where(f => f.FieldType == typeof(string)).ToArray();
                Check(identityFields.Length == fields.Count, "Main literal coverage includes every string field");
                foreach (var f in identityFields) {
                    Check((string)f.GetValue(main) == fields[f.Name], "Main literal: " + f.Name);
                    Check((string)f.GetValue(main) != (string)f.GetValue(test), "Test isolation: " + f.Name);
                }
                Check(InstanceIdentity.VpnHost == @"Global\RemoteAgents-VpnHost", "shared host mutex literal");
                Check(main.DefaultHome == Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "RemoteAgents"), "Main home");
                Check(main.HelperInstallDirectory == Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.ProgramFiles), "RemoteAgents", "Helper"), "Main helper image");
                Check(main.HelperDataDirectory == Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.CommonApplicationData), "RemoteAgents", "Helper"), "Main helper data");
                Check(main.DefaultHome != test.DefaultHome && main.HelperInstallDirectory != test.HelperInstallDirectory && main.HelperDataDirectory != test.HelperDataDirectory, "isolated directories");
                Check(test.Name == "RemoteAgentsTest" && test.ExeName == "RemoteAgentsTest.exe" && test.ServiceName == "RemoteAgentsTestNet", "Test names");
                Check(test.VpnAdapter == "RATest-VPN" && test.LanAdapter == "RATest-LAN" && test.TunAdapter == "RATest-TUN", "Test adapters");
                var ports = new Dictionary<string, int> { { "sshPort", 2222 }, { "channelSocksPort", 2223 }, { "syncPort", 22001 }, { "lanProxyPort", 17880 }, { "vpnInPort", 17881 }, { "probePortBase", 26000 }, { "socksPortBase", 28000 }, { "apiPort", 29090 } };
                foreach (var port in ports) { Check(main.Ports[port.Key] == port.Value, "Main port " + port.Key); Check(test.Ports[port.Key] == port.Value + 100, "Test port " + port.Key); }
                Check(!main.Ports.Values.Intersect(test.Ports.Values).Any() && test.Ports.Values.Distinct().Count() == ports.Count, "disjoint ports");
                Check(main.ChannelSshAddress == "127.0.0.2" && test.ChannelSshAddress == "127.0.0.3", "channel addresses");
                foreach (var own in new[] { main, test }) {
                    var other = own == main ? test : main;
                    own.ValidateProduct(new Dictionary<string, object> { { "product", own.Name } });
                    Mismatch(() => own.ValidateProduct(new Dictionary<string, object> { { "product", other.Name } }), "product mismatch " + own.Name);
                }
                main.ValidateProduct(new Dictionary<string, object>());
                Mismatch(() => test.ValidateProduct(new Dictionary<string, object>()), "Test rejects legacy unlabelled manifest");
                string foreign = Identity.Current.IsTest ? main.Name : test.Name;
                Mismatch(() => Manifest.Parse(Json.Encode(new { product = foreign })), "manifest rejects foreign before download");
                Check(UpdateProbe.Read(() => new Manifest { Data = new Dictionary<string, object> { { "product", foreign } } }, "1", "1", v => false, false).Offer == UpdateOffer.Failed, "probe rejects foreign product");
                string root = Path.Combine(Path.GetTempPath(), "identity-tests-" + Guid.NewGuid().ToString("N"));
                try {
                    var engine = new UpdateEngine(root, "1.0.0");
                    Mismatch(() => engine.Prepare(new Manifest { Data = new Dictionary<string, object> { { "product", foreign } } }, p => { throw new Exception("fetch called"); }, p => true, (d, p) => { }, CancellationToken.None), "engine rejects foreign object before fetch");
                } finally { if (Directory.Exists(root)) Directory.Delete(root, true); }
                Check(main.DiskEnabled && main.BridgeEnabled && main.HappierEnabled && main.LanEnabled, "Main features unchanged");
                Check(!test.DiskEnabled && !test.BridgeEnabled && !test.HappierEnabled && !test.LanEnabled, "Test features disabled");
                foreach (string component in new[] { "disk", "control", "bridge", "happier", "lan" }) Check(!test.AllowsComponent(component) && main.AllowsComponent(component), "component gate " + component);
                foreach (string section in new[] { "disk", "bridge", "account", "lan" }) Check(!test.AllowsSection(section) && main.AllowsSection(section), "section gate " + section);
                Check(test.AllowsComponent("transport") && test.AllowsComponent("vpn"), "Test transport and VPN enabled");
                Check(test.LogDevice("original") == "Ноут-TEST" && main.LogDevice("original") == "original", "log device");
                var namedProfile = new Dictionary<string, object> { { "device", new Dictionary<string, object> { { "name", "  Рабочий компьютер  " } } } };
                Check(ConfigProfile.DeviceName(namedProfile) == "Рабочий компьютер", "profile device name preserved in both builds");
                var shipper = new LogShipper("unused", "unused", null, null, ConfigProfile.DeviceName(namedProfile), "host", "1", () => DateTime.MinValue);
                Check((string)typeof(LogShipper).GetField("device", BindingFlags.Instance | BindingFlags.NonPublic).GetValue(shipper) ==
                    (Identity.Current.IsTest ? "Ноут-TEST" : "Рабочий компьютер"), "only log shipping substitutes Test device name");
                string[] taskArgs = null; int taskCalls = 0;
                NetHelperInstall.RemoveInstanceTasks(args => { taskCalls++; taskArgs = args; });
                Check(taskCalls == (Identity.Current.IsTest ? 1 : 0), "Main uninstall never enumerates or removes scheduled tasks");
                if (Identity.Current.IsTest) {
                    Check(taskArgs.Take(3).SequenceEqual(new[] { "-NoProfile", "-NonInteractive", "-Command" }) && taskArgs.Length == 4, "Test uninstall PowerShell arguments");
                    Check(taskArgs[3].Contains("-like 'RATest-TUN-*'") && taskArgs[3].Contains("-like 'RemoteAgentsTest settings rollback *'") &&
                        !taskArgs[3].Contains("RemoteAgents-TUN-") && !taskArgs[3].Contains("'RemoteAgents settings rollback "), "Test uninstall selects only Test tasks");
                }
                Check(Product.Name == Identity.Current.Name && Product.ExeName == Identity.Current.ExeName && NetHelperInstall.ServiceName == Identity.Current.ServiceName && NetHelperProtocol.PipeName == Identity.Current.PipeName, "consumers use build identity");
                Check(VpnTun.InterfaceName == Identity.Current.VpnAdapter && LanTun.InterfaceName == Identity.Current.LanAdapter, "adapter consumers");
                Check(NetPorts.Entries(new Dictionary<string, object>(), false, true).Single(p => p.Name == "channel-ssh").Host == Identity.Current.ChannelSshAddress, "probe channel address uses identity");
                var diagConfig = new Dictionary<string, object> { { "transport", new Dictionary<string, object> { { "diag", "no-revision,gc-collect" } } } };
                Check(main.TransportEnvironment(() => { throw new Exception("Main constructed Configuration"); })["RA_TRANSPORT_DIAG"] == null, "Main transport never invokes config factory");
                int configReads = 0;
                Check(test.TransportEnvironment(() => { configReads++; return diagConfig; })["RA_TRANSPORT_DIAG"] == "no-revision,gc-collect" && configReads == 1, "Test transport reads config once");
                Check(Identity.Current.TransportEnvironment(() => { if (!Identity.Current.IsTest) throw new Exception("Main constructed Configuration"); return diagConfig; })["RA_INSTANCE"] ==
                    (Identity.Current.IsTest ? "Test" : "Main"), "supervisor lazy config path follows build identity");
                Check(main.TransportEnvironment(diagConfig)["RA_TRANSPORT_DIAG"] == null, "Main ignores transport.diag");
                Check(test.TransportEnvironment(diagConfig)["RA_TRANSPORT_DIAG"] == "no-revision,gc-collect", "Test forwards transport.diag verbatim");
                Check(main.TransportEnvironment(diagConfig)["RA_INSTANCE"] == "Main" && test.TransportEnvironment(diagConfig)["RA_INSTANCE"] == "Test", "child instance comes from build");
                Check(test.TransportEnvironment(new Dictionary<string, object>())["RA_TRANSPORT_DIAG"] == null, "Test missing diag clears inherited value");
                Json.Map(diagConfig["transport"])["diag"] = new object[0];
                Check(test.TransportEnvironment(diagConfig)["RA_TRANSPORT_DIAG"] == null, "Test non-string diag ignored");
                Json.Map(diagConfig["transport"])["diag"] = "no-network\0RA_INSTANCE=Main";
                Check(test.TransportEnvironment(diagConfig)["RA_TRANSPORT_DIAG"] == null, "NUL cannot inject child environment entries");
                Json.Map(diagConfig["transport"])["diag"] = " ";
                Check(test.TransportEnvironment(diagConfig)["RA_TRANSPORT_DIAG"] == null, "Test blank diag ignored");
                Environment.SetEnvironmentVariable("RA_TRANSPORT_DIAG", "inherited");
                foreach (var identity in new[] { main, test }) {
                    var variables = identity.TransportEnvironment(new Dictionary<string, object> { { "transport", new Dictionary<string, object> { { "diag", "no-network" } } } });
                    string block = NativeJob.EnvironmentBlock(variables);
                    Check(block.EndsWith("\0\0") && block.Contains("RA_INSTANCE=" + (identity.IsTest ? "Test" : "Main") + "\0"), "native child identity block");
                    Check(identity.IsTest ? block.Contains("RA_TRANSPORT_DIAG=no-network\0") : !block.Contains("RA_TRANSPORT_DIAG="), "native child diagnostics gate");
                    Check(Environment.GetEnvironmentVariable("RA_TRANSPORT_DIAG") == "inherited", "child environment does not mutate parent");
                }
                Environment.SetEnvironmentVariable("RA_INSTANCE", Identity.Current.IsTest ? "Main" : "Test"); Identity.ConfigureEnvironment();
                Check(Environment.GetEnvironmentVariable("RA_TRANSPORT_DIAG") == null, "startup discards inherited diagnostics");
                Check(Environment.GetEnvironmentVariable("RA_INSTANCE") == (Identity.Current.IsTest ? "Test" : "Main"), "EXE overwrites inherited identity");
                if (Identity.Current.IsTest) {
                    var profile = new Dictionary<string, object> { { "server", new object() }, { "bridge", new object() }, { "disk", new object() }, { "happier", new object() }, { "lan", new object[0] } };
                    foreach (string s in new[] { "disk", "bridge", "account", "lan" }) Check(!ConfigSections.Present(profile, s), "config section disabled " + s);
                    Check(!ConfigSections.DiskDescribed(profile) && !TrayBridge.Enabled(new Dictionary<string, object>()), "Disk and bridge ignore config defaults");
                    string command; Dictionary<string, object> request;
                    Check(!NetHelperProtocol.TryRequest("{\"cmd\":\"lan.apply\",\"networks\":[],\"socksPort\":17980}", out command, out request), "helper refuses LAN apply");
                    Check(!WindowModel.SetupSections.Intersect(new[] { 2, 3, 4, 6 }).Any(), "setup cannot enable disabled features");
                    bool refused = false; try { test.ValidateHome(main.DefaultHome); } catch (InvalidDataException) { refused = true; } Check(refused, "Test refuses Main home");
                }
                Console.WriteLine("IdentityTests " + Identity.Current.Name + ": PASS (" + checks + " checks)"); return 0;
            } catch (Exception e) { Console.Error.WriteLine(e); return 1; }
        }
    }
}
