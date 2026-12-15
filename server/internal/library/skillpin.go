package library

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// DigestRE is what a pinned digest looks like.
var DigestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// PinnedSkill resolves a bot's pin on a Library skill (plan P2.26, option
// A) for a bot of crewID, and returns the pin filled in (name and digest)
// with the skill's SKILL.md text. The bot service calls it when a skill is
// pinned and again each time it applies the bot's Agent, so what reaches a
// prompt is always what was reviewed:
//
//   - the entry is a skill the crew's bots may use: organisation scope, or
//     this crew's own (a personal skill is its owner's, not a crew's);
//   - the version is published (or deprecated, which still works); a draft,
//     a version in review and a retired one are refused;
//   - the version's artifact, rebuilt from what the store holds, has the
//     digest recorded when it was reviewed, and the digest the pin names.
//
// A pin with no digest takes the version's; that is how a person pins a
// version without copying its digest.
func (s *Service) PinnedSkill(ctx context.Context, crewID string, pin store.SkillPin) (store.SkillPin, string, error) {
	e, err := s.Store.GetLibraryEntry(ctx, pin.Entry)
	if errors.Is(err, store.ErrNotFound) {
		return pin, "", fmt.Errorf("%w: no Library skill %s", ErrNotFound, pin.Entry)
	}
	if err != nil {
		return pin, "", err
	}
	if Kind(e.Kind) != KindSkill {
		return pin, "", fmt.Errorf("%w: %s is a %s, not a skill", ErrInvalid, e.Name, e.Kind)
	}
	switch {
	case Scope(e.Scope) == ScopeOrganisation:
	case Scope(e.Scope) == ScopeCrew && e.ScopeID == crewID && crewID != "":
	default:
		// Said the same way as a skill that does not exist, so a pin does
		// not tell anyone what another crew or person keeps.
		return pin, "", fmt.Errorf("%w: no Library skill %s that this crew's bots may use", ErrNotFound, pin.Entry)
	}
	versions, err := s.Store.ListLibraryVersions(ctx, e.ID)
	if err != nil {
		return pin, "", err
	}
	var v store.LibraryVersion
	found := false
	for _, x := range versions {
		if x.Semver == pin.Version {
			v, found = x, true
			break
		}
	}
	if !found {
		return pin, "", fmt.Errorf("%w: skill %s has no version %s", ErrNotFound, e.Name, pin.Version)
	}
	if v.Status != store.LibraryPublished && v.Status != store.LibraryDeprecated {
		return pin, "", fmt.Errorf("%w: skill %s %s is %s; only a published version can be used", ErrNotAllowed, e.Name, v.Semver, v.Status)
	}
	if pin.Digest != "" && pin.Digest != v.Digest {
		return pin, "", fmt.Errorf("%w: skill %s %s is not the version that was pinned (digest %s, pinned %s)", ErrNotAllowed, e.Name, v.Semver, v.Digest, pin.Digest)
	}
	if err := verifyDigest(e, v); err != nil {
		return pin, "", err
	}
	body := v.Files["SKILL.md"]
	if body == "" {
		return pin, "", fmt.Errorf("%w: skill %s %s has no SKILL.md", ErrInvalid, e.Name, v.Semver)
	}
	pin.Name, pin.Digest = e.Name, v.Digest
	return pin, body, nil
}

// verifyDigest rebuilds a version's artifact from what the store holds and
// checks it is the one that was reviewed: the build is deterministic, and an
// entry's scope cannot change once a version has been sent for review
// (ScopeMayChange), so the same content always gives the same digest.
func verifyDigest(e store.LibraryEntry, v store.LibraryVersion) error {
	files, err := artifactFiles(e, v)
	if err != nil {
		return err
	}
	art, err := BuildArtifact(files, artifactAnnotations(e, v))
	if err != nil {
		return err
	}
	if !DigestRE.MatchString(v.Digest) || art.Digest != v.Digest {
		return fmt.Errorf("%w: %s %s %s has changed since it was reviewed (digest %s, reviewed %s)", ErrNotAllowed, e.Kind, e.Name, v.Semver, art.Digest, v.Digest)
	}
	return nil
}
