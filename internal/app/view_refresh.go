package app

import (
	"sync/atomic"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type viewKey struct {
	revision uint64
	size     ui.Size
	bar      ui.TitleBar
	dark     bool
	bg       style.Color
}

// shellKey is the window chrome that should remount its scaffold. Data
// revisions publish through revision alone and repaint through bindings.
// Window size is excluded: layout regions bind ctx.Size() and remount through
// frameLayoutKey without discarding composer inputs.
type shellKey struct {
	bar  ui.TitleBar
	dark bool
	bg   style.Color
}

// viewRefresh publishes application snapshots on the native window's loop.
type viewRefresh struct {
	mounted atomic.Pointer[mountedView]
}

// A pending post belongs to its own mounting. The native host may discard
// posts after a window closes, so they cannot gate a replacement window.
type mountedView struct {
	context  *ui.Context
	revision *ui.Signal[uint64]
	pending  atomic.Bool
}

func (r *viewRefresh) mount(draw func()) {
	ui.DynamicOn(r.bind(), func(viewKey) { draw() })
}

func (r *viewRefresh) bind() func() viewKey {
	ctx := ui.Current()
	mount := &mountedView{context: ctx, revision: ui.NewSignal(uint64(0))}
	r.mounted.Store(mount)
	ui.OnCleanup(func() { r.mounted.CompareAndSwap(mount, nil) })
	size, bar := ctx.Size(), ctx.TitleBar()
	return func() viewKey {
		t := ctx.Theme()
		return viewKey{mount.revision.Get(), size.Get(), bar.Get(), t.Dark, t.Background}
	}
}

// bindShell registers the mounted revision and returns a key for the native
// scaffold alone. Call revision to follow application data publishes.
func (r *viewRefresh) bindShell() (shell func() shellKey, revision func() uint64) {
	ctx := ui.Current()
	mount := &mountedView{context: ctx, revision: ui.NewSignal(uint64(0))}
	r.mounted.Store(mount)
	ui.OnCleanup(func() { r.mounted.CompareAndSwap(mount, nil) })
	bar := ctx.TitleBar()
	return func() shellKey {
			t := ctx.Theme()
			return shellKey{bar.Get(), t.Dark, t.Background}
		}, mount.revision.Get
}

func (r *viewRefresh) publish() {
	mount := r.mounted.Load()
	if mount == nil || !mount.pending.CompareAndSwap(false, true) {
		return
	}
	mount.context.Post(func() {
		mount.pending.Store(false)
		if r.mounted.Load() == mount {
			mount.revision.Update(func(revision uint64) uint64 { return revision + 1 })
		}
	})
}
