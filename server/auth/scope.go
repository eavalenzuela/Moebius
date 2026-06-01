package auth

import (
	"context"
	"fmt"

	"github.com/eavalenzuela/Moebius/shared/models"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ResolveScope expands an APIScope into the set of allowed device IDs.
// Returns nil if scope is nil (meaning unrestricted / unscoped key).
// All scope fields are unioned: GroupIDs ∪ TagIDs ∪ SiteIDs ∪ DeviceIDs.
func ResolveScope(ctx context.Context, pool *pgxpool.Pool, tenantID string, scope *models.APIScope) (map[string]struct{}, error) {
	if scope == nil {
		return nil, nil
	}

	allowed := make(map[string]struct{})

	// Direct device IDs
	for _, id := range scope.DeviceIDs {
		allowed[id] = struct{}{}
	}

	// Expand groups → device IDs
	for _, groupID := range scope.GroupIDs {
		rows, err := pool.Query(ctx,
			`SELECT dg.device_id FROM device_groups dg
			 JOIN devices d ON d.id = dg.device_id
			 WHERE dg.group_id = $1 AND d.tenant_id = $2`,
			groupID, tenantID,
		)
		if err != nil {
			return nil, fmt.Errorf("expand group %s: %w", groupID, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan group device: %w", err)
			}
			allowed[id] = struct{}{}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate group devices: %w", err)
		}
	}

	// Expand tags → device IDs
	for _, tagID := range scope.TagIDs {
		rows, err := pool.Query(ctx,
			`SELECT dt.device_id FROM device_tags dt
			 JOIN devices d ON d.id = dt.device_id
			 WHERE dt.tag_id = $1 AND d.tenant_id = $2`,
			tagID, tenantID,
		)
		if err != nil {
			return nil, fmt.Errorf("expand tag %s: %w", tagID, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan tag device: %w", err)
			}
			allowed[id] = struct{}{}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate tag devices: %w", err)
		}
	}

	// Expand sites → device IDs
	for _, siteID := range scope.SiteIDs {
		rows, err := pool.Query(ctx,
			`SELECT ds.device_id FROM device_sites ds
			 JOIN devices d ON d.id = ds.device_id
			 WHERE ds.site_id = $1 AND d.tenant_id = $2`,
			siteID, tenantID,
		)
		if err != nil {
			return nil, fmt.Errorf("expand site %s: %w", siteID, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan site device: %w", err)
			}
			allowed[id] = struct{}{}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate site devices: %w", err)
		}
	}

	return allowed, nil
}

// DeviceInScope returns true if the device is within the allowed set.
// If allowed is nil (unscoped key), all devices are in scope.
func DeviceInScope(allowed map[string]struct{}, deviceID string) bool {
	if allowed == nil {
		return true
	}
	_, ok := allowed[deviceID]
	return ok
}

// DeviceScopeAllowed resolves the caller's scope and reports whether deviceID
// falls within it. It exists so call sites cannot accidentally fail open: any
// error resolving the scope is returned to the caller, which MUST treat it as a
// denial (an error evaluating scope must never fall through to allow). A nil
// scope (unrestricted key) yields (true, nil).
func DeviceScopeAllowed(ctx context.Context, pool *pgxpool.Pool, tenantID string, scope *models.APIScope, deviceID string) (bool, error) {
	allowed, err := ResolveScope(ctx, pool, tenantID, scope)
	if err != nil {
		return false, err
	}
	return DeviceInScope(allowed, deviceID), nil
}

// ResolveTarget expands a job target into the set of device IDs it references,
// scoped to the given tenant. It shares JobTarget's field shape with APIScope,
// so resolution reuses ResolveScope. Returns nil for a nil target.
func ResolveTarget(ctx context.Context, pool *pgxpool.Pool, tenantID string, target *models.JobTarget) (map[string]struct{}, error) {
	if target == nil {
		return nil, nil
	}
	return ResolveScope(ctx, pool, tenantID, &models.APIScope{
		GroupIDs:  target.GroupIDs,
		TagIDs:    target.TagIDs,
		SiteIDs:   target.SiteIDs,
		DeviceIDs: target.DeviceIDs,
	})
}

// FilterDeviceIDs returns only the device IDs that are within the allowed set.
// If allowed is nil (unscoped key), all device IDs are returned unchanged.
func FilterDeviceIDs(allowed map[string]struct{}, deviceIDs []string) []string {
	if allowed == nil {
		return deviceIDs
	}
	var filtered []string
	for _, id := range deviceIDs {
		if _, ok := allowed[id]; ok {
			filtered = append(filtered, id)
		}
	}
	return filtered
}

// ScopeHasField returns true if the scope names any ID in the given dimension.
// It is a pure predicate about scope contents — do NOT use it to gate resource
// management. Scope is device-centric (see IsScoped): a key restricted on one
// dimension is restricted on all of them, so authorization gates use IsScoped
// (key restricted at all?) plus IDInScopeField (explicit grant?), not this.
func ScopeHasField(scope *models.APIScope, field string) bool {
	if scope == nil {
		return false
	}
	switch field {
	case "groups":
		return len(scope.GroupIDs) > 0
	case "tags":
		return len(scope.TagIDs) > 0
	case "sites":
		return len(scope.SiteIDs) > 0
	case "devices":
		return len(scope.DeviceIDs) > 0
	default:
		return false
	}
}

// IsScoped reports whether the key carries any scope restriction at all.
// A nil scope is an unrestricted key (subject only to RBAC); any non-nil scope
// — even one that names a single dimension — restricts the key.
//
// The group/tag/site handlers gate on this rather than on ScopeHasField for the
// specific resource type, because scope is device-centric: a key that restricts
// any dimension is restricted on ALL resource management. A key scoped only to
// device_ids therefore manages no groups/tags/sites (an empty sibling dimension
// grants nothing — see IDInScopeField), and cannot create new ones.
func IsScoped(scope *models.APIScope) bool {
	return scope != nil
}

// ScopeIsSubset returns true if `inner` is a subset of `outer`.
// If outer is nil, inner is always a valid subset (unrestricted parent).
// If inner is nil, it's unrestricted — only valid if outer is also nil.
func ScopeIsSubset(outer, inner *models.APIScope) bool {
	if outer == nil {
		return true // unrestricted parent allows any child scope
	}
	if inner == nil {
		return false // unrestricted child under a restricted parent is not allowed
	}
	return allInSet(inner.GroupIDs, outer.GroupIDs) &&
		allInSet(inner.TagIDs, outer.TagIDs) &&
		allInSet(inner.SiteIDs, outer.SiteIDs) &&
		allInSet(inner.DeviceIDs, outer.DeviceIDs)
}

func allInSet(candidates, allowed []string) bool {
	if len(candidates) == 0 {
		return true
	}
	if len(allowed) == 0 {
		return false // candidates present but no allowed set = not a subset
	}
	set := make(map[string]struct{}, len(allowed))
	for _, id := range allowed {
		set[id] = struct{}{}
	}
	for _, id := range candidates {
		if _, ok := set[id]; !ok {
			return false
		}
	}
	return true
}

// ValidateScopeTenant checks that every group/tag/site/device ID referenced in
// the scope belongs to the given tenant. Returns an error naming the first
// offending ID. A nil scope is always valid (unrestricted).
//
// Used at token-creation and similar choke points to prevent operators from
// embedding cross-tenant IDs in a scope, which would otherwise pass FK checks
// but produce cross-tenant pollution downstream.
func ValidateScopeTenant(ctx context.Context, pool *pgxpool.Pool, tenantID string, scope *models.APIScope) error {
	if scope == nil {
		return nil
	}

	check := func(table, id string) error {
		// Table names are hardcoded constants below — never user input —
		// so the fmt.Sprintf is safe from SQL injection.
		query := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE id = $1 AND tenant_id = $2)`, table)
		var ok bool
		if err := pool.QueryRow(ctx, query, id, tenantID).Scan(&ok); err != nil {
			return fmt.Errorf("validate %s %s: %w", table, id, err)
		}
		if !ok {
			return fmt.Errorf("%s %s not found in tenant", table, id)
		}
		return nil
	}

	for _, id := range scope.GroupIDs {
		if err := check("groups", id); err != nil {
			return err
		}
	}
	for _, id := range scope.TagIDs {
		if err := check("tags", id); err != nil {
			return err
		}
	}
	for _, id := range scope.SiteIDs {
		if err := check("sites", id); err != nil {
			return err
		}
	}
	for _, id := range scope.DeviceIDs {
		if err := check("devices", id); err != nil {
			return err
		}
	}
	return nil
}

// IDInScopeField returns true if the given ID is listed in the scope's field.
// A nil scope is an unrestricted key and allows any ID.
//
// Scope is device-centric: any non-nil scope restricts the key on every resource
// dimension, so an empty matching field grants NOTHING (deny), not everything.
// A key scoped only to device_ids thus reaches no groups/tags/sites. This is the
// opposite of the device set built by ResolveScope, where dimensions are unioned;
// here each resource-management check requires an explicit grant in its own field.
func IDInScopeField(scope *models.APIScope, field, id string) bool {
	if scope == nil {
		return true
	}
	var ids []string
	switch field {
	case "groups":
		ids = scope.GroupIDs
	case "tags":
		ids = scope.TagIDs
	case "sites":
		ids = scope.SiteIDs
	case "devices":
		ids = scope.DeviceIDs
	}
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
