package domain

import (
	"errors"
	"fmt"
	"mime"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// MaxMediaByteSize bounds uploaded and generated media objects (25 MiB).
	MaxMediaByteSize int64 = 25 * 1024 * 1024
)

var (
	ErrValidation         = errors.New("media validation error")
	ErrNotFound           = errors.New("media not found")
	ErrConflict           = errors.New("media already exists")
	ErrMediaNotConfirmed  = errors.New("media not confirmed")
	ErrStorageUnavailable = errors.New("media storage is unavailable")

	// Canonical aliases matching T03 spec naming.
	ErrMediaValidation = ErrValidation
	ErrMediaNotFound   = ErrNotFound
)

// Purpose categorizes stored media assets in magatzem.media_assets.
type Purpose string

const (
	PurposeItemPhoto     Purpose = "item_photo"
	PurposeIncidentPhoto Purpose = "incident_photo"
	PurposeDocument      Purpose = "document"
	PurposeImportFile    Purpose = "import_file"
	PurposeExportReport  Purpose = "export_report"
)

// Valid reports whether p is a supported media purpose in PostgreSQL.
func (p Purpose) Valid() bool {
	switch p {
	case PurposeItemPhoto, PurposeIncidentPhoto, PurposeDocument, PurposeImportFile, PurposeExportReport:
		return true
	default:
		return false
	}
}

// ClientUploadValid reports whether a client may request a presigned upload for p.
// Server-generated export_report assets are never uploadable by clients.
func (p Purpose) ClientUploadValid() bool {
	switch p {
	case PurposeItemPhoto, PurposeIncidentPhoto, PurposeDocument, PurposeImportFile:
		return true
	default:
		return false
	}
}

// Status represents the lifecycle state of a media asset.
type Status string

const (
	StatusPendingUpload Status = "pending_upload"
	StatusReady         Status = "ready"
	StatusDeleted       Status = "deleted"
)

// Valid reports whether s is a valid media asset status.
func (s Status) Valid() bool {
	return s == StatusPendingUpload || s == StatusReady || s == StatusDeleted
}

// Asset represents a persisted record in magatzem.media_assets.
type Asset struct {
	ID              uuid.UUID  `json:"id"`
	WorkspaceID     uuid.UUID  `json:"workspaceId"`
	Bucket          string     `json:"-"`
	ObjectKey       string     `json:"-"`
	Purpose         Purpose    `json:"purpose"`
	MimeType        string     `json:"mimeType"`
	ByteSize        int64      `json:"byteSize"`
	SHA256          *string    `json:"sha256,omitempty"`
	Status          Status     `json:"status"`
	CreatedByUserID uuid.UUID  `json:"createdByUserId"`
	ConfirmedAt     *time.Time `json:"confirmedAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

var sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// IsValidUUIDv7 reports whether id is an RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// NormalizeMimeType parses and normalizes a MIME type (e.g. "image/webp; charset=utf-8" -> "image/webp").
func NormalizeMimeType(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: mimeType is required", ErrValidation)
	}
	mediaType, _, err := mime.ParseMediaType(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: invalid mimeType %q", ErrValidation, trimmed)
	}
	return strings.ToLower(mediaType), nil
}

// ExtensionForPurposeAndMime maps an allowed (purpose, mimeType) pair to a safe lowercase extension.
// Rejecting unknown MIME types prevents path traversal or arbitrary object extensions in Garage.
func ExtensionForPurposeAndMime(purpose Purpose, mimeType string) (string, error) {
	if !purpose.Valid() {
		return "", fmt.Errorf("%w: unsupported purpose %q", ErrValidation, purpose)
	}
	norm, err := NormalizeMimeType(mimeType)
	if err != nil {
		return "", err
	}

	switch purpose {
	case PurposeItemPhoto, PurposeIncidentPhoto:
		return imageExtensionForMime(norm, purpose)
	case PurposeDocument:
		if norm == "application/pdf" {
			return "pdf", nil
		}
		return imageExtensionForMime(norm, purpose)
	case PurposeImportFile:
		switch norm {
		case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
			return "xlsx", nil
		case "text/csv", "application/csv", "text/plain":
			return "csv", nil
		default:
			return "", fmt.Errorf("%w: unsupported mimeType %q for purpose %q", ErrValidation, norm, purpose)
		}
	case PurposeExportReport:
		switch norm {
		case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
			return "xlsx", nil
		case "text/csv", "application/csv":
			return "csv", nil
		case "application/pdf":
			return "pdf", nil
		default:
			return "", fmt.Errorf("%w: unsupported mimeType %q for purpose %q", ErrValidation, norm, purpose)
		}
	default:
		return "", fmt.Errorf("%w: unsupported purpose %q", ErrValidation, purpose)
	}
}

func imageExtensionForMime(norm string, purpose Purpose) (string, error) {
	switch norm {
	case "image/jpeg":
		return "jpg", nil
	case "image/png":
		return "png", nil
	case "image/webp":
		return "webp", nil
	case "image/heic":
		return "heic", nil
	case "image/heif":
		return "heif", nil
	default:
		return "", fmt.Errorf("%w: unsupported mimeType %q for purpose %q", ErrValidation, norm, purpose)
	}
}

// ValidateByteSize checks that byteSize is strictly positive and within MaxMediaByteSize.
func ValidateByteSize(byteSize int64) error {
	if byteSize <= 0 || byteSize > MaxMediaByteSize {
		return fmt.Errorf("%w: byteSize must be between 1 and %d bytes", ErrValidation, MaxMediaByteSize)
	}
	return nil
}

// NormalizeOptionalSHA256 validates an optional 64-character SHA-256 hex digest.
func NormalizeOptionalSHA256(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	norm := strings.ToLower(strings.TrimSpace(*raw))
	if !sha256HexRe.MatchString(norm) {
		return nil, fmt.Errorf("%w: sha256 must be a 64-character lowercase hex digest", ErrValidation)
	}
	return &norm, nil
}

// BuildObjectKey derives the canonical Garage S3 object key:
// workspaces/{workspace_id}/{purpose}/{yyyy}/{mm}/{media_id}.{ext}
func BuildObjectKey(workspaceID, mediaID uuid.UUID, purpose Purpose, mimeType string, createdAt time.Time) (string, error) {
	if !IsValidUUIDv7(workspaceID) {
		return "", fmt.Errorf("%w: workspaceId must be a valid UUIDv7", ErrValidation)
	}
	if !IsValidUUIDv7(mediaID) {
		return "", fmt.Errorf("%w: mediaId must be a valid UUIDv7", ErrValidation)
	}
	ext, err := ExtensionForPurposeAndMime(purpose, mimeType)
	if err != nil {
		return "", err
	}
	ts := createdAt.UTC()
	return fmt.Sprintf("workspaces/%s/%s/%04d/%02d/%s.%s",
		workspaceID.String(),
		string(purpose),
		ts.Year(),
		int(ts.Month()),
		mediaID.String(),
		ext,
	), nil
}
