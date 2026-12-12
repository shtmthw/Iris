package clipcut

import "fmt"

// Error codes returned to the model (section 8 of SPEC.md).
const (
	CodeBadArgument      = "BAD_ARGUMENT"
	CodeUnknownTool      = "UNKNOWN_TOOL"
	CodeUnknownAsset     = "UNKNOWN_ASSET"
	CodeAssetNotCuttable = "ASSET_NOT_CUTTABLE"
	CodeLicenseBlocked   = "LICENSE_BLOCKED"
	CodeInputUnsupported = "INPUT_UNSUPPORTED"
	CodeInvalidRange     = "INVALID_RANGE"
	CodeRangePastEnd     = "RANGE_PAST_END"
	CodeClipTooShort     = "CLIP_TOO_SHORT"
	CodeClipTooLong      = "CLIP_TOO_LONG"
	CodeLimitReached     = "LIMIT_REACHED"
	CodeTimeout          = "TIMEOUT"
	CodeFFmpegFailed     = "FFMPEG_FAILED"
)

var retryableCodes = map[string]bool{
	CodeBadArgument:      true,
	CodeUnknownTool:      true,
	CodeUnknownAsset:     false,
	CodeAssetNotCuttable: false,
	CodeLicenseBlocked:   false,
	CodeInputUnsupported: false,
	CodeInvalidRange:     true,
	CodeRangePastEnd:     true,
	CodeClipTooShort:     true,
	CodeClipTooLong:      true,
	CodeLimitReached:     false,
	CodeTimeout:          true,
	CodeFFmpegFailed:     false,
}

// ToolError is a mistake or refusal that is reported back to the model as
// {"error":{...}}. Any other error type returned by a Service method is an
// internal failure and is returned from Dispatch as a Go error.
type ToolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (e *ToolError) Error() string { return e.Code + ": " + e.Message }

func toolErr(code, format string, args ...any) *ToolError {
	return &ToolError{Code: code, Message: fmt.Sprintf(format, args...), Retryable: retryableCodes[code]}
}
