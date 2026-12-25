package ports

import "context"

// ImageGenerator generates one bounded JPEG from a person's explicit image prompt.
type ImageGenerator interface {
	Generate(context.Context, string, int) ([]byte, error)
}
