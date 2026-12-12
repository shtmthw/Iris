package clipcut

import (
	"context"
	"errors"
)

// ErrNotFound is returned by an AssetStore for an unknown asset id.
var ErrNotFound = errors.New("clipcut: asset not found")

// Asset is a file the pipeline has already downloaded and accepted.
type Asset struct {
	ID           string  `json:"id"`         // ^[A-Za-z0-9_-]{1,64}$, assigned by the pipeline
	RequestID    string  `json:"request_id"` // the user request this asset was found for
	Source       string  `json:"source"`     // "pexels", "pixabay", "internet_archive", "wikimedia_commons", "nasa", "europeana", "youtube", ...
	SourceURL    string  `json:"source_url"`
	LocalPath    string  `json:"local_path"` // absolute; never exposed to the model
	Title        string  `json:"title"`
	Creator      string  `json:"creator"`
	CreatorURL   string  `json:"creator_url,omitempty"`
	License      License `json:"license"`
	Downloadable bool    `json:"downloadable"` // false for discovery-only sources (YouTube)
}

// License is filled upstream from each source API's response. clipcut never infers it.
type License struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	URL                 string `json:"url"`
	AttributionRequired bool   `json:"attribution_required"`
	ShareAlike          bool   `json:"share_alike"`
	NonCommercial       bool   `json:"non_commercial"`
	NoDerivatives       bool   `json:"no_derivatives"`
}

// AssetStore is implemented by the pipeline. clipcut only reads from it.
type AssetStore interface {
	Get(ctx context.Context, id string) (Asset, error) // ErrNotFound if unknown
}
