package application

import "errors"

var (
	ErrApplicationNotFound = errors.New("application not found")
	ErrApplicationDisabled = errors.New("application disabled")
	ErrInvalidArgument     = errors.New("invalid argument")
	ErrPayloadTooLarge     = errors.New("payload too large")
)
