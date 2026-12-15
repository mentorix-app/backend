package avatar

import "errors"

var (
	// ErrNotFound means the user has no uploaded photo.
	ErrNotFound = errors.New("avatar not found")
	// ErrUserNotFound means the account does not exist (a token that outlived it).
	ErrUserNotFound = errors.New("user not found")
	// ErrUnsupportedMediaType means the declared type is neither image/jpeg nor image/png.
	ErrUnsupportedMediaType = errors.New("unsupported media type: send image/jpeg or image/png")
	// ErrInvalidImage means the bytes are not an image the service accepts. The error text says why.
	ErrInvalidImage = errors.New("invalid image")
	// ErrReadBody means the request body could not be read to the end: the client went away or
	// timed out. It is the client's problem, not a server failure.
	ErrReadBody = errors.New("could not read the request body")
)
