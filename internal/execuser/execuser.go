// Package execuser resolves user overrides for guest exec processes.
package execuser

import (
	"fmt"
	userpkg "os/user"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// darwinMaxGroups is NGROUPS_MAX on macOS, setgroups(2) fails when given more.
const darwinMaxGroups = 16

// Resolve parses a user override in user[:group] form.
//
// User and group components may be names or numeric IDs. Without a group,
// the credential also carries the user's supplementary groups.
//nolint:nestif // looks good for now
func Resolve(spec string) (*syscall.Credential, error) {
	// Split the override into user and optional group
	userPart, groupPart, _ := strings.Cut(spec, ":")
	if userPart == "" {
		return nil, fmt.Errorf("invalid user override %q", spec)
	}

	var user *userpkg.User

	uid, err := strconv.ParseUint(userPart, 10, 32)
	if err != nil {
		// Resolve named user
		user, err = userpkg.Lookup(userPart)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve user %q: %w", userPart, err)
		}

		uid, err = strconv.ParseUint(user.Uid, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse UID %q: %w", user.Uid, err)
		}
	} else if groupPart == "" {
		// Resolve numeric user to obtain their primary group
		user, err = userpkg.LookupId(userPart)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve user %q: %w", userPart, err)
		}
	}

	gid, err := strconv.ParseUint(groupPart, 10, 32)
	if err != nil {
		if groupPart == "" {
			// Use user's primary group
			gid, err = strconv.ParseUint(user.Gid, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("failed to parse GID %q: %w", user.Gid, err)
			}
		} else {
			// Resolve named group
			group, err := userpkg.LookupGroup(groupPart)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve group %q: %w", groupPart, err)
			}

			gid, err = strconv.ParseUint(group.Gid, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("failed to parse GID %q: %w", group.Gid, err)
			}
		}
	}

	credential := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}

	if groupPart == "" {
		credential.Groups, err = supplementaryGroups(user)
		if err != nil {
			return nil, err
		}
	}

	return credential, nil
}

func supplementaryGroups(user *userpkg.User) ([]uint32, error) {
	groupIDs, err := user.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("failed to list groups of user %q: %w", user.Username, err)
	}

	if runtime.GOOS == "darwin" && len(groupIDs) > darwinMaxGroups {
		groupIDs = groupIDs[:darwinMaxGroups]
	}

	groups := make([]uint32, 0, len(groupIDs))

	for _, groupID := range groupIDs {
		gid, err := strconv.ParseUint(groupID, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse GID %q: %w", groupID, err)
		}

		groups = append(groups, uint32(gid))
	}

	return groups, nil
}
