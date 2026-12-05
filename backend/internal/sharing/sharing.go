// Package sharing decides what a share holds: it starts and stops shares and
// lists the files an installation manifest offers.
package sharing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hyperion-cs/appleseum/applekit/hosting"
	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

const (
	maxSharesPerOwner = 8
)

// Owner is who a share belongs to; it outlives the browser session that started it.
type Owner struct{ Id, Name string }

func formatTargetAccount(label string, dsid uint64, user uint32) string {
	hexUser := fmt.Sprintf("0x%08x", user)
	name := strings.TrimSpace(label)
	if name == "" && dsid != 0 {
		name = strconv.FormatUint(dsid, 10)
	}
	if name == "" {
		return hexUser
	}
	return name + "; " + hexUser
}

// Start shares the selected published files under one link, synthesizing
// account-bound .sinf blobs for any portable files in the selection.
// Only one version per app may be included in a share.
func Start(ctx context.Context, s *db.Db, scope db.Scope, owner Owner, sessionId string, input wire.Selection, resolveTarget func() (ipa.TargetKey, error)) (wire.Share, error) {
	entries, err := s.SelectReadyEntries(ctx, scope, input)
	if err != nil {
		return wire.Share{}, err
	}
	if len(entries) == 0 {
		return wire.Share{}, fault.InvalidSelection
	}
	seenGroups := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Status == wire.Done && entry.GroupKey != "" {
			if seenGroups[entry.GroupKey] {
				return wire.Share{}, fault.InvalidSelection
			}
			seenGroups[entry.GroupKey] = true
		}
	}

	ids := make([]string, len(entries))
	var shareSinfs map[string]map[string][]byte
	var target ipa.TargetKey
	targetResolved := false
	defer target.Clear()
	boundHint := ""
	boundConflict := false

	for i, entry := range entries {
		if entry.Status != wire.Done {
			return wire.Share{}, fault.ActionUnavailable
		}
		path := s.PackagePath(entry.Id)
		if _, err := os.Stat(path); err != nil {
			return wire.Share{}, fault.MissingPackage
		}
		ids[i] = entry.Id

		synthesized, hasManifest, synthErr := ipa.ReadAndSynthesizePortableSinfs(path, &target, &targetResolved, resolveTarget)
		if synthErr != nil {
			if errors.Is(synthErr, ipa.ErrInvalidPortableManifest) {
				return wire.Share{}, fault.InvalidIpa
			}
			return wire.Share{}, synthErr
		}
		if !hasManifest {
			if !boundConflict {
				if inspected, err := ipa.InspectDetails(path); err == nil && len(inspected.Sinfs) > 0 && inspected.AccountHint != "" {
					if boundHint == "" {
						boundHint = inspected.AccountHint
					} else if boundHint != inspected.AccountHint {
						boundConflict = true
					}
				}
			}
			continue
		}
		if shareSinfs == nil {
			shareSinfs = make(map[string]map[string][]byte)
		}
		shareSinfs[entry.Id] = synthesized
	}

	var targetDsid, targetAccount string
	if targetResolved {
		targetDsid = strconv.FormatUint(target.Dsid, 10)
		targetAccount = formatTargetAccount(target.Label, target.Dsid, target.User)
	} else if boundHint != "" && !boundConflict {
		targetAccount = boundHint
	}

	share := db.NewShare{
		Id:            db.NewId(),
		SessionId:     sessionId,
		Owner:         owner.Id,
		Name:          owner.Name,
		TargetDsid:    targetDsid,
		TargetAccount: targetAccount,
		Packages:      ids,
		Limit:         maxSharesPerOwner,
		Sinfs:         shareSinfs,
	}
	if err := s.CreateShare(ctx, share); err != nil {
		return wire.Share{}, err
	}
	return wire.Share{Id: share.Id, Count: len(ids), TargetAccount: targetAccount}, nil
}

// Manifest lists the share's apps with the paths of their files.
func Manifest(ctx context.Context, s *db.Db, shareId string) ([]hosting.App, []Package, error) {
	files, err := s.HostedFiles(ctx, shareId)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fault.NotFound
	}
	apps := make([]hosting.App, len(files))
	packages := make([]Package, len(files))
	for i, file := range files {
		size := file.Size
		sinfs, err := s.SharePackageSinfs(ctx, shareId, file.Id)
		if err != nil {
			return nil, nil, err
		}
		if len(sinfs) > 0 {
			overlay, err := ipa.OpenSinfOverlay(s.PackagePath(file.Id), sinfs)
			if err != nil {
				return nil, nil, err
			}
			size = overlay.Size()
			overlay.Close()
		}
		packages[i] = Package{Id: file.Id, Size: size}
		apps[i] = hosting.App{Metadata: ipa.Metadata{Bundle: file.Bundle, Version: file.Version, Name: file.Name}, Path: FilePath(shareId, file.Id)}
	}
	return apps, packages, nil
}

func FilePath(shareId, fileId string) string { return "/packages/" + shareId + "/" + fileId + ".ipa" }

func ManifestPath(shareId string) string { return "/manifests/" + shareId + ".plist" }

// File returns the path and any overlay SINF entries for a file in an active share.
func File(ctx context.Context, s *db.Db, shareId, fileId string) (string, map[string][]byte, error) {
	if _, err := s.HostedSize(ctx, shareId, fileId); err != nil {
		return "", nil, err
	}
	sinfs, err := s.SharePackageSinfs(ctx, shareId, fileId)
	if err != nil {
		return "", nil, err
	}
	return s.PackagePath(fileId), sinfs, nil
}
