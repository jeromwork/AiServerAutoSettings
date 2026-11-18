using System.Drawing;
using System.Drawing.Drawing2D;
using System.Windows.Forms;

namespace RemoteAgents.Launcher
{
    // Paint corners instead of setting Region: child HWNDs retain their rectangular layout at every DPI.
    internal class CardPanel : Panel
    {
        int radius = 8;
        GraphicsPath outline;
        SolidBrush fill;
        Pen border;
        int pathDpi;
        internal int Radius
        {
            get { return radius; }
            set { if (radius == value) return; radius = value; RebuildPath(); Invalidate(); }
        }

        internal CardPanel()
        {
            SetStyle(ControlStyles.UserPaint | ControlStyles.AllPaintingInWmPaint |
                ControlStyles.OptimizedDoubleBuffer | ControlStyles.ResizeRedraw, true);
            DoubleBuffered = true;
            BackColor = Theme.Card;
            ForeColor = Theme.Text;
            Font = Theme.Body;
            Padding = new Padding(16, 12, 16, 12);
            AutoSize = true;
            AutoSizeMode = AutoSizeMode.GrowAndShrink;
        }

        void RebuildPath()
        {
            if (outline != null) { outline.Dispose(); outline = null; }
            pathDpi = DeviceDpi;
            if (!IsDisposed && !Disposing && ClientSize.Width >= 2 && ClientSize.Height >= 2)
                outline = Theme.RoundedRectangle(new RectangleF(0.5F, 0.5F, Width - 1F, Height - 1F), Theme.Px(this, Radius));
        }
        protected override void OnSizeChanged(System.EventArgs e)
        { RebuildPath(); base.OnSizeChanged(e); }
        protected override void OnDpiChangedAfterParent(System.EventArgs e)
        { RebuildPath(); base.OnDpiChangedAfterParent(e); }
        protected override void OnBackColorChanged(System.EventArgs e)
        {
            if (fill != null) fill.Dispose();
            fill = IsDisposed || Disposing ? null : new SolidBrush(BackColor);
            base.OnBackColorChanged(e);
        }
        void EnsurePaintResources()
        {
            if (outline == null || pathDpi != DeviceDpi) RebuildPath();
            if (fill == null) fill = new SolidBrush(BackColor);
            if (border == null) border = new Pen(Theme.Border);
        }
        protected override void Dispose(bool disposing)
        {
            if (disposing) {
                if (outline != null) { outline.Dispose(); outline = null; }
                if (fill != null) { fill.Dispose(); fill = null; }
                if (border != null) { border.Dispose(); border = null; }
            }
            base.Dispose(disposing);
        }

        protected override void OnPaintBackground(PaintEventArgs e)
        {
            e.Graphics.Clear(Parent == null ? Theme.Window : Parent.BackColor);
            if (ClientSize.Width < 2 || ClientSize.Height < 2) return;
            e.Graphics.SmoothingMode = SmoothingMode.AntiAlias;
            EnsurePaintResources();
            e.Graphics.FillPath(fill, outline);
        }

        protected override void OnPaint(PaintEventArgs e)
        {
            base.OnPaint(e);
            if (ClientSize.Width < 2 || ClientSize.Height < 2) return;
            e.Graphics.SmoothingMode = SmoothingMode.AntiAlias;
            EnsurePaintResources();
            e.Graphics.DrawPath(border, outline);
        }
    }
}
