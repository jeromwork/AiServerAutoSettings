using System;
using System.IO;

namespace RemoteAgents.Launcher
{
    // Opt-in diagnostics: identifiers and lengths only, never UI text or secrets.
    internal static class UiTrace
    {
        internal static readonly bool Enabled = Environment.GetEnvironmentVariable("RA_UI_TRACE") == "1"
            || File.Exists(Path.Combine(Program.DefaultHome, "ui-trace.on"));
        static readonly object gate = new object();
        static Journal journal;
        static DateTime minute = DateTime.UtcNow;
        static int written, dropped;

        internal static void Initialize(string home)
        {
            if (!Enabled) return;
            lock (gate) {
                if (journal != null) return;
                try { journal = new Journal(home); } catch { /* Diagnostics must not prevent startup. */ }
            }
        }
        internal static void Note(string what)
        {
            if (!Enabled) return;
            lock (gate) {
                if (journal == null) return;
                var now = DateTime.UtcNow;
                if ((now - minute).TotalMinutes >= 1) {
                    minute = now; written = 0;
                    if (dropped > 0) { journal.Write("ui.change dropped=" + dropped); written++; dropped = 0; }
                }
                if (written >= 30) { if (dropped < int.MaxValue) dropped++; return; }
                journal.Write("ui.change " + what); written++;
            }
        }
    }
}
