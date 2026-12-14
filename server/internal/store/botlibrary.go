package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Bot library use modes (P1.26).
const (
	// BotLibraryUse follows new versions of the library bot, unless pinned.
	BotLibraryUse = "use"
	// BotLibraryCopy is a crew-owned copy that no longer follows.
	BotLibraryCopy = "copy"
)

// BotLibraryUseRow is a bot a crew made from a library bot.
type BotLibraryUseRow struct {
	BotID           string
	EntryID         string
	CrewID          string
	Mode            string
	VersionID       string
	PinnedVersionID string
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const botLibraryUseColumns = `bot_id, entry_id, crew_id, mode, version_id, pinned_version_id, created_by, created_at, updated_at`

func scanBotLibraryUse(row pgx.Row) (BotLibraryUseRow, error) {
	var u BotLibraryUseRow
	err := row.Scan(&u.BotID, &u.EntryID, &u.CrewID, &u.Mode, &u.VersionID, &u.PinnedVersionID, &u.CreatedBy, &u.CreatedAt, &u.UpdatedAt)
	return u, mapErr(err)
}

// CreateBotLibraryUse records where a bot came from.
func (s *Store) CreateBotLibraryUse(ctx context.Context, u BotLibraryUseRow) (BotLibraryUseRow, error) {
	return scanBotLibraryUse(s.pool.QueryRow(ctx, `
		INSERT INTO bot_library_use (bot_id, entry_id, crew_id, mode, version_id, pinned_version_id, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+botLibraryUseColumns,
		u.BotID, u.EntryID, u.CrewID, u.Mode, u.VersionID, u.PinnedVersionID, u.CreatedBy))
}

// GetBotLibraryUse returns where a bot came from, or ErrNotFound.
func (s *Store) GetBotLibraryUse(ctx context.Context, botID string) (BotLibraryUseRow, error) {
	return scanBotLibraryUse(s.pool.QueryRow(ctx, `SELECT `+botLibraryUseColumns+` FROM bot_library_use WHERE bot_id = $1`, botID))
}

// SetBotLibraryVersion records the version a bot has now and the version
// it is pinned to ("" follows new versions).
func (s *Store) SetBotLibraryVersion(ctx context.Context, botID, versionID, pinnedVersionID string) (BotLibraryUseRow, error) {
	return scanBotLibraryUse(s.pool.QueryRow(ctx, `
		UPDATE bot_library_use SET version_id = $2, pinned_version_id = $3, updated_at = now()
		WHERE bot_id = $1 RETURNING `+botLibraryUseColumns, botID, versionID, pinnedVersionID))
}

// BotLibraryFollowers lists the uses of a library bot that follow new
// versions: mode use and not pinned.
func (s *Store) BotLibraryFollowers(ctx context.Context, entryID string) ([]BotLibraryUseRow, error) {
	return s.botLibraryUses(ctx, `WHERE entry_id = $1 AND mode = 'use' AND pinned_version_id = '' ORDER BY created_at`, entryID)
}

// BotLibraryUses lists every bot made from a library bot.
func (s *Store) BotLibraryUses(ctx context.Context, entryID string) ([]BotLibraryUseRow, error) {
	return s.botLibraryUses(ctx, `WHERE entry_id = $1 ORDER BY created_at`, entryID)
}

func (s *Store) botLibraryUses(ctx context.Context, where string, args ...any) ([]BotLibraryUseRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+botLibraryUseColumns+` FROM bot_library_use `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BotLibraryUseRow
	for rows.Next() {
		u, err := scanBotLibraryUse(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
