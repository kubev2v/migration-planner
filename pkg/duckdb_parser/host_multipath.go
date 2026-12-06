package duckdb_parser

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kubev2v/migration-planner/pkg/inventory"
)

type hostMultipathFacts struct {
	luns         []inventory.HostStorageLun
	nvmeTopology []inventory.HostNvmeInterface
}

// Aggregate each child relation independently so that unrelated path and
// namespace counts cannot inflate each other. A host can move or be renamed
// between imports, so only the vCenter and host IDs identify its storage owner.
const hostMultipathQuery = `
WITH owners AS (
    SELECT DISTINCT LOWER(TRIM("VI SDK UUID")) AS source_id,
        TRIM("Object ID") AS host_id
    FROM vhost
    WHERE source_id NOT IN ('', 'vm') AND host_id != ''
), paths AS (
    SELECT "VI SDK UUID", "Host ID", "LUN ID",
        to_json(list(struct_pack(key := "Path Key", name := "Path Name",
            lunRef := "Path LUN Reference", adapterKey := "HBA Key",
            adapterDevice := "HBA Device", slot := "Path Slot", state := "State",
            systemState := "System State", legacyState := "Legacy State",
            isWorkingPath := "Is Working Path", targetTransport := "Target Transport"::JSON)
            ORDER BY "Path Slot", "Path ID")) AS records
    FROM vhostpath
    GROUP BY "VI SDK UUID", "Host ID", "LUN ID"
), luns AS (
    SELECT "VI SDK UUID", "Host ID",
        to_json(list(struct_pack(key := m."SCSI Disk Key",
            canonicalName := m."Canonical Name", lunUuid := m."LUN UUID",
            multipath := struct_pack(logicalUnitKey := m."Logical Unit Key",
                logicalUnitId := m."Logical Unit ID", policy := m."Policy",
                preferredPath := m."Preferred Path", storageArrayTypePolicy := m."Storage Array Type Policy",
                pathSource := m."Path Source",
                paths := CASE WHEN m."Paths Reported" THEN COALESCE(p.records, '[]'::JSON) END))
            ORDER BY m."Canonical Name", m."LUN ID")) AS records
    FROM vhostmultipath m
    LEFT JOIN paths p USING ("VI SDK UUID", "Host ID", "LUN ID")
    GROUP BY "VI SDK UUID", "Host ID"
), nvme AS (
    SELECT "VI SDK UUID", "Host ID",
        to_json(list(struct_pack(key := "Interface Key", adapterKey := "Adapter Key",
            connectedControllers := "Controllers"::JSON)
            ORDER BY "Interface Key")) AS records
    FROM vhostnvme
    GROUP BY "VI SDK UUID", "Host ID"
)
SELECT owner.source_id, owner.host_id,
    COALESCE(luns.records, '[]')::VARCHAR,
    COALESCE(nvme.records, '[]')::VARCHAR
FROM owners owner
LEFT JOIN luns ON luns."VI SDK UUID" = owner.source_id AND luns."Host ID" = owner.host_id
LEFT JOIN nvme ON nvme."VI SDK UUID" = owner.source_id AND nvme."Host ID" = owner.host_id
WHERE luns.records IS NOT NULL OR nvme.records IS NOT NULL
`

func (p *Parser) loadHostMultipath(ctx context.Context, result map[string]hostStorageFacts) error {
	rows, err := p.db.QueryContext(ctx, hostMultipathQuery)
	if err != nil {
		return fmt.Errorf("querying host multipath: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var source, host, luns, nvme string
		err = rows.Scan(&source, &host, &luns, &nvme)
		if err != nil {
			return fmt.Errorf("scanning host multipath row: %w", err)
		}

		var facts hostMultipathFacts
		err = json.Unmarshal([]byte(luns), &facts.luns)
		if err != nil {
			return fmt.Errorf("decoding host multipath LUNs: %w", err)
		}
		err = json.Unmarshal([]byte(nvme), &facts.nvmeTopology)
		if err != nil {
			return fmt.Errorf("decoding host NVMe topology: %w", err)
		}

		hostFacts := result[host]
		if hostFacts.bySource == nil {
			hostFacts.bySource = make(map[string]hostMultipathFacts)
		}
		hostFacts.bySource[source] = facts
		result[host] = hostFacts
	}
	return rows.Err()
}

func mergeHostStorageLuns(legacy, scoped []inventory.HostStorageLun) []inventory.HostStorageLun {
	if len(scoped) == 0 {
		return legacy
	}
	if len(legacy) == 0 {
		return scoped
	}

	var candidates [3]map[string][]int
	for i := range candidates {
		candidates[i] = make(map[string][]int)
	}
	for i, lun := range legacy {
		for kind, id := range hostLunIdentifiers(lun) {
			if id != "" {
				candidates[kind][id] = append(candidates[kind][id], i)
			}
		}
	}

	matches := make([]int, len(scoped))
	claims := make([]int, len(legacy))
	for i, lun := range scoped {
		ids := hostLunIdentifiers(lun)
		match := -1
	checkIdentifiers:
		for kind, id := range ids {
			for _, candidate := range candidates[kind][id] {
				if candidate == match || !compatibleHostLunIdentifiers(ids, hostLunIdentifiers(legacy[candidate])) {
					continue
				}
				if match != -1 {
					match = -1
					break checkIdentifiers
				}
				match = candidate
			}
		}
		matches[i] = match
		if match >= 0 {
			claims[match]++
		}
	}

	// Hosts can reuse the same cached storage facts in several inventory views.
	merged := append(make([]inventory.HostStorageLun, 0, len(legacy)+len(scoped)), legacy...)
	for i, lun := range scoped {
		match := matches[i]
		if match < 0 || claims[match] != 1 {
			merged = append(merged, lun)
			continue
		}
		row := &merged[match]
		row.Multipath = lun.Multipath
		if row.Key == "" {
			row.Key = lun.Key
		}
		if row.CanonicalName == "" {
			row.CanonicalName = lun.CanonicalName
		}
		if row.LunUUID == "" {
			row.LunUUID = lun.LunUUID
		}
	}
	return merged
}

func hostLunIdentifiers(lun inventory.HostStorageLun) [3]string {
	return [3]string{lun.Key, lun.CanonicalName, lun.LunUUID}
}

func compatibleHostLunIdentifiers(first, second [3]string) bool {
	for i, id := range first {
		if id != "" && second[i] != "" && id != second[i] {
			return false
		}
	}
	return true
}
