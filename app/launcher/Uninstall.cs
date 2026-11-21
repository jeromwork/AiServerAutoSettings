using System;
using System.IO;
using System.Threading;

namespace RemoteAgents.Launcher
{
    // Removes autostart and stops the tray; the installed bundle's Uninstall.ps1 removes the Disk pin. User files and settings stay.
    internal static class Uninstall
    {
        static void RemoveTestHome(string home)
        {
            // Custom --home folders can contain user files; only the default Test installation is removable.
            if (!Path.GetFullPath(home).Equals(Path.GetFullPath(Identity.Current.DefaultHome), StringComparison.OrdinalIgnoreCase)) return;
            NetHelperInstall.RejectReparse(home);
            string exe = Path.GetFullPath(Program.Exe);
            if (exe.StartsWith(Path.GetFullPath(home).TrimEnd(Path.DirectorySeparatorChar) + Path.DirectorySeparatorChar, StringComparison.OrdinalIgnoreCase)) {
                string retired = Path.Combine(Path.GetDirectoryName(Path.GetFullPath(home)), Identity.Current.Name + "-uninstalled-" + Guid.NewGuid().ToString("N") + ".exe");
                File.Move(exe, retired);
                // The child waits for process exit, then removes the locked image. No time-based success condition.
                string cleanup = "try { $p=[Diagnostics.Process]::GetProcessById(" + System.Diagnostics.Process.GetCurrentProcess().Id + "); $p.WaitForExit(); $p.Dispose() } catch [ArgumentException] {}; Remove-Item -LiteralPath '" + retired.Replace("'", "''") + "' -Force";
                System.Diagnostics.Process.Start(new System.Diagnostics.ProcessStartInfo(Files.Executable("powershell.exe"),
                    Files.Arguments(new[] { "-NoProfile", "-NonInteractive", "-Command", cleanup })) { UseShellExecute = false, CreateNoWindow = true, WorkingDirectory = Path.GetDirectoryName(retired) });
            }
            if (Directory.Exists(home)) DeleteTree(home);
        }
        static void DeleteTree(string path)
        {
            NetHelperInstall.RejectReparse(path);
            foreach (string entry in Directory.GetFileSystemEntries(path)) {
                if ((File.GetAttributes(entry) & FileAttributes.ReparsePoint) != 0) throw new IOException("Небезопасный файл установки");
                if (Directory.Exists(entry)) DeleteTree(entry); else File.Delete(entry);
            }
            Directory.Delete(path);
        }
        public static void Run(string home)
        {
            using (var key = Microsoft.Win32.Registry.CurrentUser.CreateSubKey("Software\\Microsoft\\Windows\\CurrentVersion\\Run")) {
                var value = Convert.ToString(key.GetValue(Identity.Current.RunKey, ""));
                if (value.IndexOf(Path.Combine(home, Product.ExeName), StringComparison.OrdinalIgnoreCase) >= 0) key.DeleteValue(Identity.Current.RunKey, false);
            }
            string instance = Program.InstanceName(home, System.Security.Principal.WindowsIdentity.GetCurrent().User);
            try { Program.Forward(instance, new[] { "--exit" }); } catch { }
            // Wait until the tray has stopped before anything of it is removed.
            try { using (var running = Mutex.OpenExisting("Global\\" + instance)) {
                bool held = false;
                try { try { held = running.WaitOne(60000); } catch (AbandonedMutexException) { held = true; }
                    if (!held) throw new IOException("Закройте RemoteAgents перед удалением");
                } finally { if (held) running.ReleaseMutex(); }
            } } catch (WaitHandleCannotBeOpenedException) { }
            FirstInstall.CleanupLegacyRun(home);
            HelperClient.UninstallElevated();
            if (!Identity.Current.IsTest) LegacyPacCleanup.Recover(home, new LegacyPacBrowser());
            if (Identity.Current.DiskEnabled && Path.GetFullPath(home).Equals(Path.GetFullPath(Program.DefaultHome), StringComparison.OrdinalIgnoreCase)) {
                string diskHome = DiskExplorerController.DefaultDiskHome;
                DiskExplorerController.RemoveIntegration(ConfigProfile.DiskRoot(ConfigProfile.Load(home)), diskHome,
                    DiskExplorerNative.CreateService(Path.Combine(diskHome, "explorer-icons"), delegate { }), DiskExplorerNative.CreateRegistry(delegate { }));
                DiskExplorerNative.CleanupIcons(Path.Combine(diskHome, "explorer-icons"));
            }
            if (Identity.Current.IsTest) { RemoveTestHome(home); return; }
            var engine = new UpdateEngine(home, Program.Version);
            // No installed bundle: nothing was ever set up beyond autostart, which is already removed.
            if (engine.Current.Length == 0) return;
            string script = Path.Combine(engine.Folder(engine.Current), "build", "Uninstall.ps1");
            string output = Path.Combine(home, "state", "uninstall-output.tmp"); Directory.CreateDirectory(Path.GetDirectoryName(output));
            try {
                if (External.Run("powershell.exe", new[] { "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script, "-Home", home }, home, output, 180000, 1024 * 1024, CancellationToken.None) != 0) throw new IOException("Удаление не завершено");
            } finally { if (File.Exists(output)) File.Delete(output); }
        }
    }
}
