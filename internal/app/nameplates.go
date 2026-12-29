package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"

	"github.com/dukerupert/hiri/internal/platform/vision"
)

// NameplateReader reads a machine's details out of a photo.
type NameplateReader interface {
	Enabled() bool
	Read(ctx context.Context, image []byte, mediaType string) (*vision.Nameplate, error)
}

// PhotoStore keeps nameplate photos.
type PhotoStore interface {
	PutObject(ctx context.Context, key string, body []byte, contentType string) error
	PresignGetURL(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// NameplateService turns a photo of a nameplate into form fields, and keeps the
// photo. It writes nothing to the register: a person checks what was read and
// saves the form. Part of the equipment service module.
type NameplateService struct {
	reader NameplateReader
	photos PhotoStore
}

// NewNameplateService creates a new NameplateService. photos may be nil, in
// which case photos are read and not kept.
func NewNameplateService(reader NameplateReader, photos PhotoStore) *NameplateService {
	return &NameplateService{reader: reader, photos: photos}
}

// Enabled reports whether scanning is configured.
func (s *NameplateService) Enabled() bool { return s != nil && s.reader != nil && s.reader.Enabled() }

// CanShowPhotos reports whether stored photos can be opened.
func (s *NameplateService) CanShowPhotos() bool { return s != nil && s.photos != nil }

// NameplateScan is what one photo gave us.
type NameplateScan struct {
	vision.Nameplate
	// PhotoKey is blank when the photo was not kept.
	PhotoKey string `json:"photo_key"`
}

// photoExtensions are the formats the reader takes, and doubles as the list of
// what may be uploaded.
var photoExtensions = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp"}

// Scan reads a photo and stores it. Failing to store it is not failing to read
// it: the fields are what the person is waiting for.
//
// The photo is stored before the machine is saved, so abandoning the form
// leaves one behind. They are small and hold nothing but a label.
func (s *NameplateService) Scan(ctx context.Context, image []byte) (*NameplateScan, error) {
	mediaType := http.DetectContentType(image)
	ext, ok := photoExtensions[mediaType]
	if !ok {
		return nil, ErrNameplateUnreadable
	}
	plate, err := s.reader.Read(ctx, image, mediaType)
	if err != nil {
		if errors.Is(err, vision.ErrUnreadable) {
			return nil, ErrNameplateUnreadable
		}
		return nil, fmt.Errorf("scan nameplate: %w", err)
	}
	scan := &NameplateScan{Nameplate: *plate}
	if s.photos != nil {
		key := "nameplates/" + uuid.NewString() + "." + ext
		if err := s.photos.PutObject(ctx, key, image, mediaType); err != nil {
			slog.WarnContext(ctx, "nameplate photo not kept", "error", err.Error())
		} else {
			scan.PhotoKey = key
		}
	}
	return scan, nil
}

var photoKeyPattern = regexp.MustCompile(`^nameplates/[0-9a-f-]{36}\.(jpg|png|webp)$`)

// ValidPhotoKey reports whether key names a nameplate photo. The key makes a
// round trip through the browser, and the same bucket holds shipping labels:
// without this an edited form could have the server hand out one of those.
func ValidPhotoKey(key string) bool { return photoKeyPattern.MatchString(key) }

// PhotoURL returns a short-lived address for a stored photo.
func (s *NameplateService) PhotoURL(ctx context.Context, key string) (string, error) {
	if !s.CanShowPhotos() || !ValidPhotoKey(key) {
		return "", ErrEquipmentNotFound
	}
	return s.photos.PresignGetURL(ctx, key, 5*time.Minute)
}
