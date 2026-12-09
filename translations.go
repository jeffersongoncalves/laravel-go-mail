package laravelmail

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.laravel.com/config"
)

// Locales are the locales of the translatable columns, read by Register from the env.
type Locales struct {
	// Available is APP_AVAILABLE_LOCALES (comma list), else [APP_LOCALE] (default en).
	Available []string
	// Fallback is APP_FALLBACK_LOCALE (default en): tried when a locale has no text.
	Fallback string
}

// LocalesFromEnv reads APP_AVAILABLE_LOCALES, APP_LOCALE and APP_FALLBACK_LOCALE.
func LocalesFromEnv(env *config.Env) Locales {
	var available []string
	for l := range strings.SplitSeq(env.String("APP_AVAILABLE_LOCALES", ""), ",") {
		if l = strings.TrimSpace(l); l != "" {
			available = append(available, l)
		}
	}
	if len(available) == 0 {
		available = []string{env.String("APP_LOCALE", "en")}
	}
	return Locales{Available: available, Fallback: env.String("APP_FALLBACK_LOCALE", "en")}
}

// Translations is a translatable column: a locale → text map stored as JSON, the same
// storage as spatie/laravel-translatable ({"en":"..","pt_BR":".."}).
type Translations map[string]string

// Get returns the text of exactly locale, "" when missing.
func (t Translations) Get(locale string) string { return t[locale] }

// Set sets the text of locale. t must not be nil.
func (t Translations) Set(locale, value string) Translations {
	t[locale] = value
	return t
}

// Locales returns the locales with a value, sorted.
func (t Translations) Locales() []string { return slices.Sorted(maps.Keys(t)) }

// TranslateWith returns the text of locale, falling back to fallback, then to any non-empty
// text (like the PHP provider's fallback(fallbackAny: true)). "" when there's none.
func (t Translations) TranslateWith(locale, fallback string) string {
	if v := t[locale]; v != "" {
		return v
	}
	if v := t[fallback]; v != "" {
		return v
	}
	for _, l := range t.Locales() {
		if t[l] != "" {
			return t[l]
		}
	}
	return ""
}

// Translate is TranslateWith using the configured fallback locale. ctx must carry the app.
func (t Translations) Translate(ctx context.Context, locale string) string {
	return t.TranslateWith(locale, From(ctx).Locales().Fallback)
}

// Value stores the map as a JSON object (nil as {}).
func (t Translations) Value() (driver.Value, error) {
	if t == nil {
		return "{}", nil
	}
	data, err := json.Marshal(map[string]string(t))
	return string(data), err
}

// Scan reads a JSON object column.
func (t *Translations) Scan(src any) error {
	var data []byte
	switch src := src.(type) {
	case string:
		data = []byte(src)
	case []byte:
		data = src
	case nil:
		*t = Translations{}
		return nil
	default:
		return fmt.Errorf("translations: a JSON column holds text, not %T", src)
	}
	m := map[string]string{}
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("translations: %w", err)
	}
	*t = m
	return nil
}
