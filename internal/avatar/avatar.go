package avatar

import (
	"context"
	"encoding/json"

	"github.com/tayga/tms/internal/storage"
)

type Image struct {
	Data string `json:"data"`
	Hash string `json:"hash"`
}

func UpdatedAtMillis(ctx context.Context, store storage.Driver, userID string) (int64, error) {
	updated, err := store.SettingUpdatedAt(ctx, "profile.avatar."+userID)
	if err != nil {
		return 0, err
	}
	directory, err := store.SettingUpdatedAt(ctx, "profile.directory_avatar."+userID)
	if err != nil {
		return 0, err
	}
	if directory.After(updated) {
		updated = directory
	}
	if updated.IsZero() {
		return 0, nil
	}
	return updated.UnixMilli(), nil
}

func Get(ctx context.Context, store storage.Driver, userID string) (Image, error) {
	local, err := get(ctx, store, "profile.avatar."+userID)
	if err != nil || local.Data != "" {
		return local, err
	}
	return get(ctx, store, "profile.directory_avatar."+userID)
}

func get(ctx context.Context, store storage.Driver, key string) (Image, error) {
	value, _, err := store.GetSetting(ctx, key)
	if err != nil {
		return Image{}, err
	}
	if value == "" {
		return Image{}, nil
	}
	var image Image
	err = json.Unmarshal([]byte(value), &image)
	return image, err
}
func Save(ctx context.Context, store storage.Driver, userID string, image Image) error {
	return save(ctx, store, "profile.avatar."+userID, image)
}

func SaveDirectory(ctx context.Context, store storage.Driver, userID string, image Image) error {
	key := "profile.directory_avatar." + userID
	old, err := get(ctx, store, key)
	if err != nil || old.Hash == image.Hash {
		return err
	}
	return save(ctx, store, key, image)
}

func save(ctx context.Context, store storage.Driver, key string, image Image) error {
	data, err := json.Marshal(image)
	if err != nil {
		return err
	}
	return store.PutSetting(ctx, key, string(data))
}
