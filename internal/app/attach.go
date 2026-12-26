package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"

	"fx-desktop/internal/app/chrome"
)

// imageExtensions are the file types the picker offers. They are what fx
// accepts (measured, §12.3.2); the bytes still decide the declared type, so a
// mislabelled file is caught rather than sent under a false name.
var imageExtensions = []string{"png", "jpg", "jpeg", "gif", "webp"}

// imageBatchBytes is what one drop may read in total. base64 costs a third on
// the wire, so three quarters of the prompt limit is the most raw image data a
// message can carry; refusing the rest here keeps a long file list from
// loading far more than any message could hold (N5).
const imageBatchBytes = chrome.MaxPromptBytes / 4 * 3

// pendingImage is a file a worker has read, waiting for the app loop to attach
// it.
type pendingImage struct {
	name string
	data []byte
}

// decodeImageAttachment decodes and thumbnails one validated image. It is a
// variable so tests can count decodes without changing production behavior.
var decodeImageAttachment = chrome.NewImageAttachmentWithin

func draftImageLimitMessage() string {
	return fmt.Sprintf("a message carries at most %d images; remove one first", maxDraftImages)
}

func maxRawForEncoded(encoded int) int {
	if encoded <= 0 {
		return 0
	}
	raw := encoded / 4 * 3
	if raw > imageBatchBytes {
		return imageBatchBytes
	}
	return raw
}

// composerImageRoom snapshots the composer's remaining image count and encoded
// byte budget on the UI thread so background workers never read mutable chatUI.
func composerImageRoom(s *ProjectWindow) (slots, remEncoded int) {
	slots = maxDraftImages - len(s.chatUI.Attachments)
	if slots < 0 {
		slots = 0
	}
	usedEncoded := len(s.chatUI.Draft)
	for _, a := range s.chatUI.Attachments {
		usedEncoded += encodedSize(len(a.Data))
	}
	remEncoded = chrome.MaxPromptBytes - usedEncoded
	if remEncoded < 0 {
		remEncoded = 0
	}
	return slots, remEncoded
}

// imageBatch is one attachment request: the files it will read, and the
// identity it must still have when the result is ready to publish.
//
// A batch is not cancelled by a newer one — two drops are two additions to the
// same composer — but a replaced conversation or a closed window retires it,
// and a result is only attached while its own batch and conversation are still
// current (N1).
type imageBatch struct {
	// conversation is the generation of the session that asked for the
	// images. A replacement advances it; this batch's result then belongs to
	// a draft the user can no longer see.
	conversation uint64
	paths        []string
	// pasted is an image the clipboard handed over rather than a file. The
	// system read happens on the main thread, because that is where the
	// clipboard lives; everything after it — validating, decoding, budgeting
	// — is worker work like a dropped file's (R5).
	pasted     []byte
	pastedName string
	// pending is the window's compressed-byte reservation when the caller has
	// already taken one — the clipboard, whose bytes exist before the worker
	// runs. A batch started from paths takes its own reservation in the
	// worker (S5).
	pending func()
	// budgetSet marks that maxCount and maxEncoded were captured on the UI
	// thread when the batch was queued. Direct callers leave it false and get
	// one full draft's limits.
	budgetSet  bool
	maxCount   int
	maxEncoded int
	ctx        context.Context
	cancel     context.CancelFunc

	// Settlement state, guarded by mu. The worker owns the batch until it
	// hands the result off: it stores the pending-budget release and the
	// loaded/refused result here, then queues a closure that references
	// only the batch. The reservation therefore stays held while the
	// result waits for the app loop — releasing it in the worker (as a
	// defer did) let a second batch reserve the same bytes before the
	// first was adopted. adoptImages (or retireImageBatches for a batch
	// whose callback will never run) settles the release exactly once.
	mu        sync.Mutex
	release   func()
	loaded    []chrome.Attachment
	refused   []string
	handedOff bool
}

// setRelease records the pending-budget release the worker took for this
// batch (or the caller took beforehand, for a paste).
func (b *imageBatch) setRelease(release func()) {
	b.mu.Lock()
	b.release = release
	b.mu.Unlock()
}

// settle hands the recorded reservation back, exactly once.
func (b *imageBatch) settle() {
	b.mu.Lock()
	release := b.release
	b.release = nil
	b.mu.Unlock()
	if release != nil {
		release()
	}
}

func (b *imageBatch) handedOffNow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.handedOff
}

// finishResult stores the worker's result on the batch and drops the
// worker's input references (pasted bytes, paths) it no longer needs.
func (b *imageBatch) finishResult(loaded []chrome.Attachment, refused []string) {
	b.mu.Lock()
	b.loaded = loaded
	b.refused = refused
	b.handedOff = true
	b.pasted = nil
	b.pastedName = ""
	b.paths = nil
	b.mu.Unlock()
}

// takeResult removes and returns the stored result; inputs are dropped too.
func (b *imageBatch) takeResult() ([]chrome.Attachment, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded, refused := b.loaded, b.refused
	b.loaded, b.refused = nil, nil
	b.pasted = nil
	b.pastedName = ""
	b.paths = nil
	return loaded, refused
}

// clearInputs drops the worker's input references when it exits without
// handing off (cancellation, refusal before publish).
func (b *imageBatch) clearInputs() {
	b.mu.Lock()
	b.pasted = nil
	b.pastedName = ""
	b.paths = nil
	b.mu.Unlock()
}

// attachImageFiles turns dropped or chosen files into images on the next
// message. Everything that fails says why: a drop that quietly did nothing
// looks like the app is broken.
//
// The disk work — stat, the size check, the read and the decode — happens on a
// worker. Attaching an image is not a reason to freeze the composer on a slow
// disk, and the size is bounded before the read so a huge file is never loaded
// only to be refused (§2.1, N5).
func (c *Coordinator) attachImageFiles(s *ProjectWindow, paths []string) {
	if s == nil || s.chat == nil || len(paths) == 0 {
		return
	}
	c.attachImageFilesFor(s, paths, s.swap.generation())
}

// attachImageFilesFor is the same request with the conversation generation
// captured where the user expressed the intent — before a system dialog or a
// queued main-thread callback could wait for a different conversation. A
// picker opened for A does not attach through B (N1).
func (c *Coordinator) attachImageFilesFor(s *ProjectWindow, paths []string, conversation uint64) {
	if s == nil || s.chat == nil || len(paths) == 0 {
		return
	}
	if s.swap.generation() != conversation {
		return
	}
	slots, remEncoded := composerImageRoom(s)
	c.enqueueImageBatch(s, &imageBatch{
		conversation: conversation,
		paths:        append([]string(nil), paths...),
		budgetSet:    true,
		maxCount:     slots,
		maxEncoded:   remEncoded,
	})
}

// enqueueImageBatch gives a batch its lifetime and starts the worker. A batch
// is retired by a replaced conversation or a closed window, so the lifetime is
// the window's, not the caller's.
func (c *Coordinator) enqueueImageBatch(s *ProjectWindow, batch *imageBatch) {
	ctx, cancel := context.WithCancel(s.lifetime())
	batch.ctx, batch.cancel = ctx, cancel
	s.mu.Lock()
	s.images = append(s.images, batch)
	s.mu.Unlock()
	go c.readImageBatch(s, batch)
}

// readImageBatch reads one drop, item by item, within the batch's byte budget
// and with the batch's cancellation checked between files. Decoding happens
// here as well: a high-resolution image is the most expensive part of the
// request, and the app loop must not pay it (N5).
//
// The batch is admitted by the window before it reads anything, and the
// batch itself holds that reservation until its result is adopted or
// discarded on the app loop: one drop's worth of compressed data is what a
// window holds at a time, however many drops arrive at once (S5).
func (c *Coordinator) readImageBatch(s *ProjectWindow, batch *imageBatch) {
	if batch.cancel != nil {
		defer batch.cancel()
	}
	// Ownership of the pending reservation transfers to the batch: the
	// worker settles it on every exit that does not hand the result to the
	// app loop, and adoptImages settles it after adoption (or
	// retireImageBatches settles a handed-off batch whose callback was
	// dropped). Dispatch only queues — it does not run the callback — so
	// releasing in the worker would free the bytes before adoption.
	handedOff := false
	defer func() {
		batch.clearInputs()
		if !handedOff {
			batch.settle()
		}
	}()
	publish := func(loaded []chrome.Attachment, refused []string) {
		batch.finishResult(loaded, refused)
		handedOff = true
		s.dispatch(func() { c.adoptImages(s, batch) })
	}
	if batch.pending != nil {
		batch.setRelease(batch.pending)
	}
	maxCount := maxDraftImages
	remEncoded := chrome.MaxPromptBytes
	if batch.budgetSet {
		maxCount = batch.maxCount
		remEncoded = batch.maxEncoded
	}
	hasWork := len(batch.pasted) > 0 || len(batch.paths) > 0
	if hasWork && maxCount <= 0 {
		if batch.ctx.Err() != nil {
			return
		}
		publish(nil, []string{draftImageLimitMessage()})
		return
	}
	byteCap := maxRawForEncoded(remEncoded)
	if hasWork && byteCap <= 0 {
		if batch.ctx.Err() != nil {
			return
		}
		publish(nil, []string{fmt.Sprintf("the drop is over %s in total; add the rest in another message",
			chrome.HumanSize(imageBatchBytes))})
		return
	}
	if batch.pending == nil {
		// The window's admission for compressed bytes, taken once for the
		// whole batch before anything is read and given back when the
		// result is adopted or discarded (S5). Reserving everything at
		// once is what makes the wait deadlock-free: a batch that waits
		// holds nothing while it waits.
		need := batchBytes(batch, byteCap)
		release, err := s.imagePending.reserve(batch.ctx, need)
		if err != nil {
			if batch.ctx.Err() != nil {
				return
			}
			// Too large for this window to ever hold: say so, instead of
			// queueing a drop that could never be admitted.
			publish(nil, []string{err.Error()})
			return
		}
		batch.setRelease(release)
	}
	candidates := len(batch.paths)
	if len(batch.pasted) > 0 {
		candidates++
	}
	loaded := make([]chrome.Attachment, 0, min(candidates, maxCount))
	var refused []string
	if len(batch.pasted) > 0 {
		// Clipboard bytes were already in memory when the paste was admitted,
		// so this batch holds them from the start rather than reading them.
		attachment, err := c.prepareImage(s, batch.ctx, batch.pastedName, batch.pasted)
		if batch.ctx.Err() != nil {
			return
		}
		if err != nil {
			refused = append(refused, err.Error())
		} else {
			remEncoded -= encodedSize(len(batch.pasted))
			loaded = append(loaded, attachment)
		}
	}
	for _, path := range batch.paths {
		if batch.ctx.Err() != nil {
			// Retired: the draft, conversation or window that asked for this
			// is gone. Publish nothing at all.
			return
		}
		if len(loaded) >= maxCount {
			refused = append(refused, draftImageLimitMessage())
			break
		}
		allowance := maxRawForEncoded(remEncoded)
		if allowance <= 0 {
			refused = append(refused, fmt.Sprintf("the drop is over %s in total; add the rest in another message",
				chrome.HumanSize(imageBatchBytes)))
			break
		}
		image, err := readImageFile(batch.ctx, path, min(allowance, chrome.MaxImageBytes))
		if err != nil {
			refused = append(refused, err.Error())
			continue
		}
		// The window's budget, not the batch's: a second drop shares it, so
		// two batches cannot each assume they own the memory (R5).
		attachment, err := c.prepareImage(s, batch.ctx, image.name, image.data)
		if err != nil {
			if batch.ctx.Err() != nil {
				return
			}
			refused = append(refused, err.Error())
			continue
		}
		remEncoded -= encodedSize(len(image.data))
		loaded = append(loaded, attachment)
	}
	if batch.ctx.Err() != nil {
		return
	}
	publish(loaded, refused)
}

// prepareImage validates and decodes one image on a worker, inside the window's
// decode budget. The header is read first, so the pixels a compressed file
// claims are refused before they are allocated; the reservation is taken
// between the two and released however the decode ends — success, refusal or
// cancellation (R5).
func (c *Coordinator) prepareImage(s *ProjectWindow, ctx context.Context, name string, data []byte) (chrome.Attachment, error) {
	limit := s.imageBudget.imageLimit()
	info, err := chrome.InspectImage(name, data, limit)
	if err != nil {
		return chrome.Attachment{}, err
	}
	// The peak, not just the pixel buffer: the decoder's working set and the
	// preview bitmap are alive at the same time as the decoded image (T25).
	release, err := s.imageBudget.reserve(ctx, info.EstimatedDecodePeakBytes())
	if err != nil {
		if ctx.Err() != nil {
			return chrome.Attachment{}, ctx.Err()
		}
		return chrome.Attachment{}, fmt.Errorf("%s: %w", name, err)
	}
	defer release()
	// The reservation is granted under the budget's lock, but a cancellation
	// can land between the grant and the decode. Checking once more means a
	// retired draft does not pay for decoding an image nobody will see (S3).
	// A decode that has already started cannot be interrupted — the result is
	// discarded instead.
	if err := ctx.Err(); err != nil {
		return chrome.Attachment{}, err
	}
	return decodeImageAttachment(name, data, limit)
}

// errImageChanged marks a file whose length changed between the handle
// stat that sized the read and the read itself.
var errImageChanged = errors.New("changed while it was being read")

// readSized reads exactly size bytes from r into a single allocation of
// size+1: the extra byte is the witness that the source did not grow past
// the size the batch reserved for. A source that shrank, or grew at all,
// is refused rather than loaded past its reservation; callers may retry
// the whole batch with fresh sizes.
func readSized(r io.Reader, size, limit int) ([]byte, error) {
	if size < 0 || size > limit {
		return nil, fmt.Errorf("size %d over limit %d", size, limit)
	}
	data := make([]byte, size+1)
	n, err := io.ReadFull(r, data)
	if n == size && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
		return data[:n], nil
	}
	if err == nil {
		// Filled the witness byte: the source is longer than sized for.
		return nil, errImageChanged
	}
	if n < size {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errImageChanged
		}
		return nil, err
	}
	return nil, err
}

// readImageFile bounds one image's read and reports what went wrong in words a
// person can act on.
//
// The size is checked from Lstat first, so a FIFO is refused without being
// opened (opening one for reading blocks until a writer arrives). The opened
// file is checked again as a regular file and its size sizes one exact
// allocation (plus a witness byte), so a stable file is read without the
// repeated growth io.ReadAll would pay. A file that grows or shrinks
// between the checks and the read is refused as changed, never loaded
// past the bytes the batch reserved (N5).
func readImageFile(ctx context.Context, path string, limit int) (pendingImage, error) {
	name := filepath.Base(path)
	info, err := os.Lstat(path)
	if err != nil {
		return pendingImage{}, fmt.Errorf("%s is not a file", name)
	}
	if !info.Mode().IsRegular() {
		return pendingImage{}, fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > int64(limit) {
		return pendingImage{}, imageTooLarge(name, info.Size(), limit)
	}
	if err := ctx.Err(); err != nil {
		return pendingImage{}, err
	}
	file, err := os.Open(path)
	if err != nil {
		return pendingImage{}, fmt.Errorf("could not read %s", name)
	}
	defer file.Close()
	// The path could have been replaced between the check and the open; the
	// handle is what will actually be read, and its size sizes the buffer.
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return pendingImage{}, fmt.Errorf("%s is not a regular file", name)
	}
	if opened.Size() > int64(limit) {
		return pendingImage{}, imageTooLarge(name, opened.Size(), limit)
	}
	data, err := readSized(file, int(opened.Size()), limit)
	if errors.Is(err, errImageChanged) {
		return pendingImage{}, fmt.Errorf("%s %s", name, errImageChanged.Error())
	}
	if err != nil {
		return pendingImage{}, fmt.Errorf("could not read %s", name)
	}
	if err := ctx.Err(); err != nil {
		return pendingImage{}, err
	}
	return pendingImage{name: name, data: data}, nil
}

// imageTooLarge names the limit that was hit: one image's own, or the budget
// the whole drop has left.
func imageTooLarge(name string, size int64, limit int) error {
	if limit < chrome.MaxImageBytes {
		return fmt.Errorf("%s does not fit in this message; the images already chosen take the rest of %s",
			name, chrome.HumanSize(imageBatchBytes))
	}
	return fmt.Errorf("%s is %s; fx takes up to %s per image",
		name, chrome.HumanSize(int(size)), chrome.HumanSize(chrome.MaxImageBytes))
}

// batchBytes is what one batch will hold while it is read: its clipboard bytes
// plus each file's size, capped at the batch's own read limit. A path that
// cannot be stat'ed adds nothing here — it is refused with its own message and
// never read, so it never holds bytes.
func batchBytes(batch *imageBatch, capBytes int) int {
	if capBytes <= 0 || capBytes > imageBatchBytes {
		capBytes = imageBatchBytes
	}
	need := int64(len(batch.pasted))
	if need >= int64(capBytes) {
		return capBytes
	}
	for _, path := range batch.paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		need += min(info.Size(), int64(chrome.MaxImageBytes))
		if need >= int64(capBytes) {
			return capBytes
		}
	}
	return int(need)
}

// adoptImages attaches what the worker read. It runs on the app loop, where
// the composer's state is owned, and only while the request that started the
// read still owns the draft (N1).
func (c *Coordinator) adoptImages(s *ProjectWindow, batch *imageBatch) {
	loaded, refused := batch.takeResult()
	// The pending reservation is released here, after adoption — on every
	// path, including a retired batch or a gone chat. If this callback is
	// dropped instead of run, retireImageBatches settles a handed-off
	// batch; the release is idempotent either way.
	defer batch.settle()
	if s == nil || s.chat == nil {
		return
	}
	s.mu.Lock()
	tracked := false
	for i, active := range s.images {
		if active == batch {
			// Delete (not append-truncate) so the vacated tail slot cannot
			// keep referencing this batch's pasted bytes or paths.
			s.images = slices.Delete(s.images, i, i+1)
			tracked = true
			break
		}
	}
	s.mu.Unlock()
	if !tracked || s.swap.generation() != batch.conversation {
		// The conversation was replaced, the window closed, or the batch was
		// retired while it read: the result belongs to a draft that is gone.
		return
	}
	refused = append(refused, c.adoptAttachments(s, loaded)...)
	// One sentence the user can act on beats a paragraph about every file in
	// the drop.
	if len(refused) > 0 {
		c.setAttachError(s, strings.Join(refused, " · "))
	}
}

// retireImageBatches cancels every read this window started and forgets them.
// Called when the conversation is replaced or the window closes; the worker's
// own check makes the same fact hold after a queued callback (§4.4).
func (s *ProjectWindow) retireImageBatches() {
	s.mu.Lock()
	batches := s.images
	s.images = nil
	s.mu.Unlock()
	for _, batch := range batches {
		if batch.cancel != nil {
			batch.cancel()
		}
		// A worker that already handed off will not settle (its callback
		// may be dropped with the window), so settle it here. A worker
		// still reading settles itself when its cancellation lands.
		if batch.handedOffNow() {
			batch.settle()
		}
	}
}

// attachImage validates one image and puts it in the composer. It returns the
// refusal as well as showing it, so a drop of several files can collect what
// went wrong and report it once. It runs the same decode path as a batch, so a
// caller that hands it bytes cannot skip the window's budget.
func (c *Coordinator) attachImage(s *ProjectWindow, name string, data []byte) error {
	if s == nil || s.chat == nil {
		return nil
	}
	attachment, err := c.prepareImage(s, context.Background(), name, data)
	if err != nil {
		c.setAttachError(s, err.Error())
		return err
	}
	if err := c.adoptAttachment(s, attachment); err != nil {
		c.setAttachError(s, err.Error())
		return err
	}
	return nil
}

// adoptAttachment puts an already validated image in the composer. The whole
// message has to fit ACP's input limit, and base64 inflates an image by a
// third: several allowed images can still add up to a prompt fx will not read.
// Checking here means the answer arrives while the user is still composing,
// not after they hit send. It uses the same size function as the submit path,
// so "adding an image" and "sending the message" cannot disagree about the
// limit; the latter also re-checks text and @ blocks added afterwards (N6).
func (c *Coordinator) adoptAttachment(s *ProjectWindow, attachment chrome.Attachment) error {
	one := [1]chrome.Attachment{attachment}
	if refused := c.adoptAttachments(s, one[:]); len(refused) > 0 {
		return errors.New(refused[0])
	}
	return nil
}

// adoptAttachments puts every already-validated image it can into the
// composer in one pass: the existing size is counted once, each incoming
// image is accumulated in input order (an image that does not fit is refused
// and later, smaller ones are still considered), and the accepted set is
// published with one new slice, one draft save and one invalidation. The
// count limit is the same maxDraftImages a saved draft can restore, so
// admission and round-trip cannot disagree. It returns one refusal message
// per refused image (the count message only once).
func (c *Coordinator) adoptAttachments(s *ProjectWindow, incoming []chrome.Attachment) []string {
	if len(incoming) == 0 {
		return nil
	}
	existing := len(s.chatUI.Attachments)
	if existing >= maxDraftImages {
		return []string{draftImageLimitMessage()}
	}
	size := len(s.chatUI.Draft)
	for _, a := range s.chatUI.Attachments {
		size += encodedSize(len(a.Data))
	}
	count := existing
	capacity := existing + min(len(incoming), maxDraftImages-existing)
	var next []chrome.Attachment
	var refused []string
	sizeMessage := ""
	for _, attachment := range incoming {
		if count >= maxDraftImages {
			refused = append(refused, draftImageLimitMessage())
			break
		}
		need := encodedSize(len(attachment.Data))
		if size+need > chrome.MaxPromptBytes {
			if sizeMessage == "" {
				sizeMessage = fmt.Sprintf("that would make the message over %s, which is all fx reads; remove an image first",
					chrome.HumanSize(chrome.MaxPromptBytes))
			}
			refused = append(refused, sizeMessage)
			continue
		}
		if next == nil {
			// Publish into a fresh slice sized only to the admissible upper
			// bound: an in-flight submission may still hold the old array, and
			// excess rejected items must not pin a giant backing array.
			next = make([]chrome.Attachment, existing, capacity)
			copy(next, s.chatUI.Attachments)
		}
		s.attachmentSeq++
		attachment.ID = s.attachmentSeq
		next = append(next, attachment)
		size += need
		count++
	}
	if next == nil {
		return refused
	}
	s.chatUI.Attachments = next
	s.draftEditGen++
	s.saveDraft(false)
	s.chatUI.AttachError = ""
	s.invalidate()
	return refused
}

// removeAttachment takes one image back out of the composer. It builds a new
// slice rather than compacting in place: an in-flight submission may still hold
// the old array as its snapshot, and reusing its capacity would make that
// snapshot describe chips it never carried (§B2).
func (c *Coordinator) removeAttachment(s *ProjectWindow, id uint64) {
	if s == nil {
		return
	}
	found := false
	for _, a := range s.chatUI.Attachments {
		if a.ID == id {
			found = true
			break
		}
	}
	if !found {
		return
	}
	kept := make([]chrome.Attachment, 0, len(s.chatUI.Attachments)-1)
	for _, a := range s.chatUI.Attachments {
		if a.ID != id {
			kept = append(kept, a)
		}
	}
	s.chatUI.Attachments = kept
	s.draftEditGen++
	s.saveDraft(false)
	s.chatUI.AttachError = ""
	s.invalidate()
}

func (c *Coordinator) setAttachError(s *ProjectWindow, message string) {
	if s == nil {
		return
	}
	s.chatUI.AttachError = message
	s.invalidate()
}

// pasteImage puts the clipboard's image into the composer. Clipboard access
// is main-thread work that may pump the loop, so it is queued out of the
// native callback that asked for it — the same reason pickFolder is.
func (c *Coordinator) pasteImage(s *ProjectWindow) {
	if s == nil || s.chat == nil {
		return
	}
	// The paste was asked for in this conversation; the clipboard read runs
	// on the main thread and must not attach into whichever conversation is
	// current by then (N1).
	conversation := s.swap.generation()
	mygo.App.WhenReady(func() { c.pasteImageOnMain(s, conversation) })
}

func (c *Coordinator) pasteImageOnMain(s *ProjectWindow, conversation uint64) {
	if s == nil || s.chat == nil || s.swap.generation() != conversation {
		return
	}
	// An image arrives as PNG whatever the system's own format was, so one
	// request covers a copied screenshot whatever made it.
	if _, ok := transfer.PreferredFormat(mygo.Clipboard.Formats(), transfer.PNG); !ok {
		c.setAttachError(s, "The clipboard has no image on it.")
		return
	}
	data, err := mygo.Clipboard.Read(transfer.PNG)
	if err != nil {
		c.setAttachError(s, "Could not read an image off the clipboard.")
		return
	}
	png, err := data.Read(transfer.PNG)
	if err != nil {
		c.setAttachError(s, "Could not read an image off the clipboard.")
		return
	}
	// The clipboard read is main-thread work; decoding is not. Handing the
	// bytes to the batch worker keeps a large paste from freezing the composer
	// and puts it under the same window budget as a dropped file (R5).
	c.admitPastedImage(s, conversation, png)
}

// admitPastedImage queues clipboard bytes for decoding, if the window can hold
// them right now. The bytes already exist by the time this runs, so they are
// admitted now or not at all: queueing them would keep them alive for as long
// as the drop ahead is still reading, which is exactly the memory that budget
// exists to bound (S5). It reports whether the paste was queued.
func (c *Coordinator) admitPastedImage(s *ProjectWindow, conversation uint64, png []byte) bool {
	if s == nil || s.chat == nil {
		return false
	}
	if len(s.chatUI.Attachments) >= maxDraftImages {
		c.setAttachError(s, draftImageLimitMessage())
		return false
	}
	if len(png) > chrome.MaxImageBytes {
		c.setAttachError(s, fmt.Sprintf("Pasted image.png is %s; fx takes up to %s per image",
			chrome.HumanSize(len(png)), chrome.HumanSize(chrome.MaxImageBytes)))
		return false
	}
	release, ok := s.imagePending.tryReserve(len(png))
	if !ok {
		c.setAttachError(s, "Another image is still being added; paste this one again in a moment.")
		return false
	}
	slots, remEncoded := composerImageRoom(s)
	c.enqueueImageBatch(s, &imageBatch{
		conversation: conversation,
		pasted:       png,
		pastedName:   "Pasted image.png",
		pending:      release,
		budgetSet:    true,
		maxCount:     slots,
		maxEncoded:   remEncoded,
	})
	return true
}

// pickImage asks for image files and attaches what comes back.
func (c *Coordinator) pickImage(s *ProjectWindow) {
	if s == nil || s.chat == nil || c.quitting() || s.pickingImage {
		return
	}
	parent := s.winSnapshot()
	// The dialog is a delay the user can feel: capture the conversation it
	// was opened for, so files chosen here cannot land in a session that
	// replaced it meanwhile (N1).
	conversation := s.swap.generation()
	s.pickingImage = true
	// A synchronous dialog cannot finish the draw it was opened from, so the
	// whole interaction is queued (see pickFolder).
	mygo.App.WhenReady(func() {
		defer func() { s.pickingImage = false }()
		if c.quitting() || (parent != nil && parent.IsDestroyed()) {
			return
		}
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   parent,
			Title:    "Attach image",
			Multiple: true,
			Filters:  []mygo.FileFilter{{Name: "Images", Extensions: imageExtensions}},
		})
		if err != nil || len(paths) == 0 || c.quitting() {
			return
		}
		if w := s.winSnapshot(); w != nil && w.IsDestroyed() {
			return
		}
		c.attachImageFilesFor(s, paths, conversation)
	})
}

// encodedSize is what base64 costs on the wire, rounded up — the number that
// matters for ACP's input limit.
func encodedSize(n int) int { return (n + 2) / 3 * 4 }
