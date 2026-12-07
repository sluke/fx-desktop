package chrome

import "github.com/egoist/mygo/ui"

// bindFormValue gives a mounted form a signal for an existing model field.
// Edits are published to the model before the form's actions read it.
func bindFormValue[T comparable](value *T) *ui.Signal[T] {
	signal := ui.NewSignal(*value)
	ui.Watch(signal.Get, func(valueNow, _ T) { *value = valueNow })
	return signal
}
