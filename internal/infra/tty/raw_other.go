//go:build !darwin && !linux

package tty

import "errors"

type termiosState struct{}

func getTermios(uintptr) (termiosState, error) {
	return termiosState{}, errors.New("raw mode unsupported")
}

func setTermios(uintptr, termiosState) error {
	return errors.New("raw mode unsupported")
}

func makeRaw(s termiosState) termiosState { return s }

func winSize(uintptr) (int, int) { return 0, 0 }

func hasInput(uintptr) bool { return false }

func WatchResize() (<-chan struct{}, func()) { return nil, func() {} }
