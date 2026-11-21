using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.Diagnostics;
using System.IO;
using System.Threading;
using System.Threading.Tasks;

namespace RemoteAgents.Launcher
{
    // Only the launcher's busy wait may produce the installation-wait hint.
    internal sealed class NetHelperBusyTimeoutException : TimeoutException
    {
        internal NetHelperBusyTimeoutException() : base(NetHelperSetup.BusyTimeout) { }
    }

    // One coordinator per launcher session: config, wizard, OTA launch and explicit retry share it.
    internal sealed class NetHelperSetup
    {
        internal const string PermissionRequired = "Нужно разрешение администратора. Локальные сети и VPN недоступны; нажмите «Установить помощника».";
        internal const string BusyTimeout = "Сетевой помощник занят более 60 секунд. Дождитесь завершения установки и повторите подключение.";
        readonly SemaphoreSlim gate = new SemaphoreSlim(1, 1);
        bool attempted;
        bool? cachedReady;
        internal int InstallGeneration { get; private set; }
        internal string Warning { get; private set; } = "";

        internal static bool Required(Dictionary<string, object> config)
        {
            var profile = Json.Map(Json.Get(config, "profile"));
            var vpn = Json.Map(Json.Get(profile, "vpn"));
            // Manual wizard / legacy settings can precede profile.vpn.
            bool vpnEnabled = vpn.ContainsKey("enabled") ? Json.Bool(vpn, "enabled") : Json.Bool(Json.Map(Json.Get(config, "vpn")), "enabled");
            return Identity.Current.LanEnabled && Json.Array(Json.Get(profile, "lan")).Length > 0 || Product.VpnEnabled && vpnEnabled;
        }

        // Production boundary used by both the WinForms callers and portable config-flow tests.
        internal static async Task<bool> ContinueApply(Func<Task<bool>> ensure, Action<Exception> failure)
        {
            try { return await ensure(); }
            catch (OperationCanceledException) { throw; }
            catch (Win32Exception error) when (error.NativeErrorCode == 1223) { failure(error); return false; }
            catch (Exception error) { failure(error); return false; }
        }

        internal static string VpnFailureMessage(Exception error)
        {
            return error is NetHelperBusyTimeoutException ? BusyTimeout :
                "Не удалось включить VPN. Проверьте подключение сетевого помощника и диагностику.";
        }

        // Shared with HelperClient so a stalled background connection cannot hang VPN activation.
        internal static async Task WaitForIdle(Func<bool> busy, CancellationToken token, int timeoutMs = 60000)
        {
            var clock = Stopwatch.StartNew();
            token.ThrowIfCancellationRequested();
            while (busy()) {
                int remaining = timeoutMs - (int)clock.ElapsedMilliseconds;
                if (remaining <= 0) throw new NetHelperBusyTimeoutException();
                await Task.Delay(Math.Min(100, remaining), token);
            }
        }

        async Task<bool> CheckReady(Func<bool> ready, CancellationToken token)
        {
            // Called under gate. Hashing and SCM reads must never run on the window thread.
            if (!cachedReady.HasValue) cachedReady = await Task.Run(ready, token);
            token.ThrowIfCancellationRequested();
            return cachedReady.Value;
        }

        internal async Task<bool> Ensure(bool required, Func<bool> ready, Func<Task> prepare, Func<Task<int>> install,
            Action<string> progress, CancellationToken token, bool retry = false)
        {
            if (!required) return true;
            await gate.WaitAsync(token);
            try {
                token.ThrowIfCancellationRequested();
                if (retry) cachedReady = null;
                if (await CheckReady(ready, token)) { Warning = ""; return true; }
                if (attempted && !retry) { progress(Warning); return false; }
                attempted = true;
                Warning = "Сетевой помощник не установлен. Нажмите «Установить помощника»; журнал: logs\\launcher.log.";
                progress("Подготавливаю сетевой помощник для локальных сетей и VPN…");
                await prepare(); // Restore and verify the pinned binary before asking for UAC.
                token.ThrowIfCancellationRequested();
                progress("Сетевой помощник отсутствует или устарел. Windows запросит одно разрешение администратора для установки. Подтвердите UAC.");
                int code;
                try { code = await install(); }
                catch (Win32Exception error) when (error.NativeErrorCode == 1223) {
                    Warning = PermissionRequired;
                    throw; // Keep the native cancellation reachable in the UI's 1223 branch.
                }
                finally { cachedReady = null; } // Even a failed/cancelled installer may have changed files.
                // Wait for the elevated installer even if the caller cancels while UAC is open.
                if (code == 1223) { Warning = PermissionRequired; throw new Win32Exception(1223); }
                if (code != 0) {
                    Warning = "Сетевой помощник не установлен (код " + code.ToString(System.Globalization.CultureInfo.InvariantCulture) + "). Нажмите «Установить помощника».";
                    throw new Win32Exception(code);
                }
                if (!await CheckReady(ready, CancellationToken.None)) {
                    Warning = "Установка не подтвердила версию и файлы службы " + Identity.Current.ServiceName + ". Нажмите «Установить помощника».";
                    throw new IOException(Warning);
                }
                Warning = ""; InstallGeneration++;
                progress("Сетевой помощник установлен. Локальные сети из конфига включатся при готовности канала до сервера.");
                token.ThrowIfCancellationRequested();
                return true;
            } catch (OperationCanceledException) {
                attempted = false; throw;
            } catch (InvalidDataException error) {
                Warning = error.Message; throw;
            } catch (FileNotFoundException error) {
                Warning = error.Message; throw;
            } catch (Exception) {
                if (Warning.Length == 0) Warning = "Не удалось проверить или установить сетевой помощник. Нажмите «Установить помощника»; журнал: logs\\launcher.log.";
                throw;
            } finally { gate.Release(); }
        }
    }
}
