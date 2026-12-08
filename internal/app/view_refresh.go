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

const (
	publishChatBit uint32 = 1 << iota
	publishShellBit
)

// A pending post belongs to its own mounting. The native host may discard
// posts after a window closes, so they cannot gate a replacement window.
type mountedView struct {
	context      *ui.Context
	revision     *ui.Signal[uint64]
	chatRevision *ui.Signal[uint64]
	pending      atomic.Uint32
}

func (r *viewRefresh) mount(draw func()) {
	ui.DynamicOn(r.bind(), func(viewKey) { draw() })
}

func (r *viewRefresh) bind() func() viewKey {
	ctx := ui.Current()
	mount := &mountedView{
		context:      ctx,
		revision:     ui.NewSignal(uint64(0)),
		chatRevision: ui.NewSignal(uint64(0)),
	}
	r.mounted.Store(mount)
	ui.OnCleanup(func() { r.mounted.CompareAndSwap(mount, nil) })
	size, bar := ctx.Size(), ctx.TitleBar()
	return func() viewKey {
		t := ctx.Theme()
		return viewKey{mount.revision.Get(), size.Get(), bar.Get(), t.Dark, t.Background}
	}
}

// bindShell registers the mounted revisions and returns a key for the native
// scaffold alone, plus separate shell and chat data revisions so pure streaming
// deltas repaint the conversation without rebuilding window chrome.
func (r *viewRefresh) bindShell() (shell func() shellKey, shellRevision func() uint64, chatRevision func() uint64) {
	ctx := ui.Current()
	mount := &mountedView{
		context:      ctx,
		revision:     ui.NewSignal(uint64(0)),
		chatRevision: ui.NewSignal(uint64(0)),
	}
	r.mounted.Store(mount)
	ui.OnCleanup(func() { r.mounted.CompareAndSwap(mount, nil) })
	bar := ctx.TitleBar()
	return func() shellKey {
			t := ctx.Theme()
			return shellKey{bar.Get(), t.Dark, t.Background}
		}, mount.revision.Get, mount.chatRevision.Get
}

func (r *viewRefresh) publish() {
	r.schedule(publishShellBit | publishChatBit)
}

func (r *viewRefresh) publishChat() {
	r.schedule(publishChatBit)
}

func (r *viewRefresh) schedule(bits uint32) {
	mount := r.mounted.Load()
	if mount == nil {
		return
	}
	if mount.pending.Or(bits) != 0 {
		return
	}
	mount.context.Post(func() {
		mask := mount.pending.Swap(0)
		if r.mounted.Load() != mount || mask == 0 {
			return
		}
		if mask&publishShellBit != 0 {
			mount.revision.Update(func(revision uint64) uint64 { return revision + 1 })
		}
		if mask&publishChatBit != 0 {
			mount.chatRevision.Update(func(revision uint64) uint64 { return revision + 1 })
		}
	})
}
