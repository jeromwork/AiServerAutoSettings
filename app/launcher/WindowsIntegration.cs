using System;
using System.Security.AccessControl;
using System.Security.Principal;
using System.Threading;

namespace RemoteAgents.Launcher
{
    internal static class WindowsIntegration
    {
        internal static int RequestUpdate()
        {
            try { using (var request = EventWaitHandle.OpenExisting(Identity.Current.UpdateNowEvent, EventWaitHandleRights.Modify)) request.Set(); return 0; }
            catch (WaitHandleCannotBeOpenedException) { return 2; }
        }
        // A native named event is the source; no polling. B2 can forward the callback to update.requested.
        internal sealed class UpdateListener : IDisposable
        {
            readonly EventWaitHandle request;
            readonly RegisteredWaitHandle subscription;
            internal UpdateListener(SecurityIdentifier sid, Action requested)
            {
                var acl = new EventWaitHandleSecurity(); acl.SetAccessRuleProtection(true, false);
                acl.AddAccessRule(new EventWaitHandleAccessRule(sid, EventWaitHandleRights.FullControl, AccessControlType.Allow));
                bool created;
                request = new EventWaitHandle(false, EventResetMode.AutoReset, Identity.Current.UpdateNowEvent, out created, acl);
                subscription = ThreadPool.RegisterWaitForSingleObject(request, (s, timedOut) => requested(), null, Timeout.Infinite, false);
            }
            public void Dispose() { subscription.Unregister(null); request.Dispose(); }
        }
    }
}
