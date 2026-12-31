package domain

import "errors"

var ErrValidation = errors.New("validation")
var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("conflict")
