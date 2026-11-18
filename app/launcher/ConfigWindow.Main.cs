using System;
using System.Collections.Generic;
using System.Drawing;
using System.Diagnostics;
using System.Linq;
using System.Windows.Forms;

namespace RemoteAgents.Launcher
{
    internal sealed partial class ConfigWindow
    {
        bool allowUnload, mainLaidOut;
        internal Action HiddenToTray;
        internal Func<string> MutationConflict;
        internal Action<bool> VpnRequested;
        internal Action<string> MainAction;
        internal bool IsApplying { get { return running || detailsWindow != null && detailsWindow.IsApplying; } }
        readonly Label syncStatus = WrapLabel(), technicalStatus = WrapLabel(), serverHealthDetails = WrapLabel(), pathStates = WrapLabel();
        readonly FlowLayoutPanel serviceActions = Stack();
        Panel detailsHost; SetupWizard detailsWindow;
        readonly FlowLayoutPanel happierAccount = new FlowLayoutPanel { AutoSize = true, FlowDirection = FlowDirection.TopDown, WrapContents = false, Visible = false };
        readonly TextBox happierKey = new TextBox { ReadOnly = true, Visible = false, Width = 280 };
        readonly Button showHappierKey = new Button { Text = "Показать ключ", AutoSize = true };
        readonly Button copyHappierKey = new Button { Text = "Копировать ключ", AutoSize = true };
        readonly Button openHappier = new Button { Text = "Открыть Happier", AutoSize = true };
        readonly Label happierCreated = new Label { AutoSize = true, UseMnemonic = false, Visible = false, Padding = new Padding(8), BackColor = Color.LightGoldenrodYellow };
        bool openingHappier;
        HappierAccountModel happierModel = new HappierAccountModel();
        readonly MetricSmoother vpnMetric = new MetricSmoother();
        Dictionary<string, object> happierData;
        bool happierLocalAvailable;
        DateTime happierReadAt = DateTime.MinValue, happierConfigStamp, happierSecretsStamp, happierVaultStamp;
        MainScreenFacts screenFacts; string screenTechnical = "", bannerAction = "", currentPage = "Главная";
        readonly ContextMenuStrip pathMenu = new ContextMenuStrip();
        readonly PathSelection pathSelection = new PathSelection();
        Action<string> choosePath;
        internal static ConfigWindow Main(string home, string bundle)
        { return new ConfigWindow(home, bundle, null, true, true); }
        internal void RebindBundle(string current)
        {
            bundle = current;
            if (session != null) session.RebindBundle(current);
            if (followingSession != null && followingSession != session) followingSession.RebindBundle(current);
            if (detailsWindow != null && !detailsWindow.IsDisposed) detailsWindow.RebindBundle(current);
            if (aboutInfo != null) aboutInfo.Text = AboutText();
        }
        void BuildMain()
        {
            Text = Product.Name; BackColor = Theme.Window; ForeColor = Theme.Text;
            Controls.Clear();
            BuildCards(); BuildPages(); BuildHappierAccount(); FitPage(pages["Главная"]);
            windowLayout.Dispose(); bottom.Dispose(); pastePanel.Dispose();
            VisibleChanged += (s, e) => { if (Visible) WindowChrome.Apply(this); };
        }
        void BuildHappierAccount()
        {
            happierAccount.Name = "happierAccount"; showHappierKey.Name = "showHappierKey";
            copyHappierKey.Name = "copyHappierKey"; openHappier.Name = "openHappier";
            RememberFlags(happierAccount, false, true); RememberFlags(showHappierKey, true, true);
            RememberFlags(copyHappierKey, true, true); RememberFlags(openHappier, true, true);
            var actions = new FlowLayoutPanel { AutoSize = true, WrapContents = true, MaximumSize = new Size(620, 0) };
            actions.Controls.Add(openHappier); actions.Controls.Add(showHappierKey); actions.Controls.Add(copyHappierKey);
            happierAccount.Controls.Add(actions); happierAccount.Controls.Add(happierKey);
            happierBody.Controls.Add(happierAccount);
            showHappierKey.Click += (s, e) => {
                if (happierKey.Visible) { HideHappierKey(); return; }
                try {
                    string key = ReadHappierKey();
                    happierKey.Text = key; happierKey.Visible = true; showHappierKey.Text = "Скрыть ключ";
                } catch (Exception) { HappierActionFailed("Не удалось прочитать ключ Happier из хранилища."); }
            };
            // Click handlers run on the STA UI thread, including Clipboard.SetText.
            copyHappierKey.Click += (s, e) => {
                try { Clipboard.SetText(ReadHappierKey()); }
                catch (Exception) { HappierActionFailed("Не удалось скопировать ключ Happier. Повторите попытку."); }
            };
            openHappier.Click += async (s, e) => {
                if (openingHappier) return;
                openingHappier = true; SetEnabled(openHappier, false);
                try {
                    RefreshHappierAccount();
                    string url = await HappierWebResolver.ResolveAsync(happierData ?? new Dictionary<string, object>(),
                        new Dictionary<string, object> { { "webappUrl", happierModel.WebUrl } }, home);
                    if (IsDisposed || Disposing) return;
                    if (url.Length == 0) { HappierActionFailed("Happier недоступен: проверьте канал или задайте webappUrl в конфиге."); return; }
                    Process.Start(new ProcessStartInfo(url) { UseShellExecute = true });
                } catch (Exception) { if (!IsDisposed) HappierActionFailed("Не удалось открыть Happier. Проверьте канал и webappUrl в конфиге."); }
                finally { openingHappier = false; if (!IsDisposed) RefreshHappierAccount(); }
            };
            VisibleChanged += (s, e) => { if (!Visible) HideHappierKey(); else RefreshHappierAccount(); };
            happierBody.SizeChanged += (s, e) => {
                int width = Math.Max(120, happierBody.ClientSize.Width - 32);
                actions.MaximumSize = new Size(width, 0);
                happierKey.Width = Math.Min(620, width);
            };
            RefreshHappierAccount();
        }
        void HideHappierKey()
        { happierKey.Clear(); happierKey.Visible = false; showHappierKey.Text = "Показать ключ"; }
        void RefreshHappierAccount()
        {
            var now = DateTime.UtcNow;
            try {
                var configStamp = System.IO.File.GetLastWriteTimeUtc(System.IO.Path.Combine(home, "config.json"));
                var secretsStamp = System.IO.Directory.GetLastWriteTimeUtc(System.IO.Path.Combine(home, "secrets"));
                var vaultStamp = System.IO.File.GetLastWriteTimeUtc(SecretVault.VaultPath(home));
                if ((now - happierReadAt).TotalSeconds >= 10 || configStamp != happierConfigStamp
                    || secretsStamp != happierSecretsStamp || vaultStamp != happierVaultStamp) {
                    happierReadAt = now; happierConfigStamp = configStamp;
                    happierSecretsStamp = secretsStamp; happierVaultStamp = vaultStamp;
                    var data = new Configuration(home).Data;
                    var current = HappierAccountModel.From(data, name => SecretVault.Has(home, name));
                    bool localAvailable = HappierWebResolver.LocalUrl(data).Length > 0;
                    if (current.Label != happierModel.Label || current.SecretName != happierModel.SecretName
                        || current.WebUrl != happierModel.WebUrl || happierModel.HasKey && !current.HasKey) HideHappierKey();
                    happierData = data; happierModel = current; happierLocalAvailable = localAvailable;
                }
            } catch (Exception) { /* Keep the last successful metadata and key-presence snapshot. */ }
            bool changed = displayFlags.GetValue(happierAccount, c => new DisplayFlags()).Visible != (happierModel.Visible || happierLocalAvailable)
                || displayFlags.GetValue(showHappierKey, c => new DisplayFlags()).Visible != happierModel.HasKey
                || displayFlags.GetValue(copyHappierKey, c => new DisplayFlags()).Visible != happierModel.HasKey;
            if (changed) happierBody.SuspendLayout();
            try {
                changed |= SetVisible(happierAccount, happierModel.Visible || happierLocalAvailable);
                changed |= SetVisible(showHappierKey, happierModel.HasKey);
                changed |= SetVisible(copyHappierKey, happierModel.HasKey);
                SetEnabled(openHappier, !openingHappier && (happierModel.WebUrl.Length > 0 || happierLocalAvailable));
            } finally { if (changed) happierBody.ResumeLayout(true); }
            Control page;
            if (changed && pages.TryGetValue(currentPage, out page)) FitPage(page);
        }
        string ReadHappierKey()
        {
            RefreshHappierAccount();
            if (!happierModel.HasKey) throw new InvalidOperationException("Ключ Happier недоступен");
            string key = SecretVault.Get(home, happierModel.SecretName);
            if (string.IsNullOrEmpty(key)) throw new InvalidOperationException("Ключ Happier недоступен");
            return key;
        }
        void HappierActionFailed(string message)
        {
            HideHappierKey();
            // Fixed text only: vault/clipboard/process exceptions must never reach journals or the UI.
            MessageBox.Show(this, message, Product.Name, MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        internal void ShowHappierAccountCreated(string message)
        {
            if (mainWindow) {
                HideHappierKey(); RefreshHappierAccount();
                happierCreated.Text = message; happierCreated.Visible = true;
                ShowPage("Главная");
            } else MessageBox.Show(this, message + "\r\nКнопки аккаунта находятся в главном окне на карточке «Happier».", Product.Name, MessageBoxButtons.OK, MessageBoxIcon.Information);
        }
        internal void ServiceActions(IEnumerable<KeyValuePair<string, Action>> actions, Action<string> selectPath)
        {
            choosePath = selectPath;
            foreach (var action in actions) {
                var a = action;
                AddButton(serviceActions, a.Key, a.Value);
                if (a.Key == "Журналы" || a.Key == "Перезапустить компоненты" || a.Key == "Проверить обновления на сервере")
                    AddButton(aboutBody, a.Key == "Проверить обновления на сервере" ? "Проверить обновления" : a.Key, a.Value);
                if (a.Key == "Проверить обновления на сервере" && mainWindow) { updateCheck = a.Value; updateButton.Visible = currentPage == "Главная"; }
            }
            serviceActions.Controls.Add(technicalStatus);
            AddButton(serviceActions, "Скопировать отчёт", () => {
                if (screenFacts == null) return;
                try { Clipboard.SetText(MainScreenModel.Report(screenFacts, screenTechnical)); }
                catch (Exception) { MessageBox.Show(this, "Не удалось скопировать отчёт. Повторите попытку.", Product.Name); }
            });
            FitPage(pages["Настройки"]); FitPage(pages["Диагностика"]);
        }
        internal void UpdateActivity(string text) { SetText(syncStatus, text); }
        internal void UpdateMain(MainScreenFacts facts, string technical, Dictionary<string, object> transport, Dictionary<string, object> health)
        {
            if (IsDisposed) return;
            screenFacts = facts; screenTechnical = technical;
            RefreshHappierAccount();
            // Card and actions share one cached snapshot, including on transient vault failures.
            facts.HappierVisible = happierModel.Visible; facts.HappierHasKey = happierModel.HasKey;
            facts.HappierLabel = happierModel.Label; facts.HappierUrl = happierModel.WebUrl;
            var view = MainScreenModel.Build(facts, vpnMetric);
            RenderCards(view, facts);
            apply.Enabled = !running && string.IsNullOrEmpty(facts.Operation);
            SetText(technicalStatus, technical);
            SetText(serverHealthDetails, ServerHealthView.Detail(health));
            var candidates = StatusView.Candidates(transport);
            SetText(pathStates, "Связь: пути к серверу\r\n" + (candidates.Length == 0 ? "Ожидается проверка путей" : string.Join("\r\n", candidates.Select(c => TrayMenuModel.CandidateLine(c, transport)))));
            // Do not replace a menu underneath a pointer; its commands retain the same PathSelection policy.
            if (pathMenu.Visible) return;
            string selected = pathSelection.Update(transport);
            var paths = candidates.Where(c => Json.Bool(c, "enabled", true))
                .Select(c => new { Tag = Json.Str(c, "tag"), Title = TrayMenuModel.CandidateLine(c, transport) }).ToList();
            paths.Insert(0, new { Tag = "", Title = "Автовыбор" });
            if (selected.Length > 0 && !paths.Any(p => p.Tag == selected)) paths.Add(new { Tag = selected, Title = selected + " — недоступен" });
            if (!pathMenu.Items.Cast<ToolStripItem>().Select(item => (string)item.Tag).SequenceEqual(paths.Select(p => p.Tag))) {
                foreach (ToolStripItem item in pathMenu.Items.Cast<ToolStripItem>().ToArray()) item.Dispose();
                pathMenu.Items.Clear();
                foreach (var path in paths) AddPath(path.Title, path.Tag, selected);
            } else for (int i = 0; i < paths.Count; i++) {
                var item = (ToolStripMenuItem)pathMenu.Items[i];
                item.Text = paths[i].Title; item.Checked = paths[i].Tag == selected;
            }
        }
        void AddPath(string title, string tag, string selected)
        {
            var item = new ToolStripMenuItem(title) { Tag = tag, Checked = tag == selected };
            item.Click += (s, e) => { pathSelection.Choose(tag); if (choosePath != null) choosePath(tag); };
            pathMenu.Items.Add(item);
        }
        void LayoutMain()
        {
            rowsPanel.Height = (int)((rows.Values.Count(r => r.Visible) * 24 + 12) * DeviceDpi / 96F);
            if (mainLaidOut) return; mainLaidOut = true;
            float scale = DeviceDpi / 96F; var area = Screen.FromControl(this).WorkingArea;
            MinimumSize = new Size(Math.Min((int)(360 * scale), area.Width - 24), Math.Min((int)(440 * scale), area.Height - 24));
            ClientSize = new Size(Math.Min((int)(420 * scale), area.Width - 40), Math.Min((int)(600 * scale), area.Height - 80));
            Bounds = MainWindowSizing.Constrain(Bounds, area);
            SizeForPage(currentPage);
        }
        void EnsureDetails()
        {
            if (detailsWindow != null && !detailsWindow.IsDisposed) return;
            detailsWindow = new SetupWizard(home, bundle, false, false);
            detailsWindow.SettingsApplied = () => {
                ConfigSession.SyncFromSettings(home);
                if (configText.Text == displayedConfigText) RefreshConfigText();
                else Log("Настройки обновлены. Ваши правки в редакторе конфига сохранены.");
            };
            detailsWindow.MutationConflict = () => running ? WindowModel.Conflict("применение настроек") : MutationConflict == null ? "" : MutationConflict();
            detailsWindow.TopLevel = false; detailsWindow.FormBorderStyle = FormBorderStyle.None;
            detailsWindow.PrepareEmbedded();
            detailsHost.Controls.Add(detailsWindow); detailsWindow.Show();
        }
        internal void OpenDetails(int section)
        { ShowPage("Раздел настроек"); EnsureDetails(); detailsWindow.OpenSection(section); }
        void ReportConflict(string message)
        {
            Log(message);
            if (mainWindow && !IsDisposed) MessageBox.Show(this, message, Product.Name);
        }
        internal void Unload()
        {
            if (IsDisposed) return;
            allowUnload = true; cancel.Cancel();
            if (detailsWindow != null) detailsWindow.CancelEmbedded();
            Dispose();
        }
    }
}
