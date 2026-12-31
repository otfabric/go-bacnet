// SPDX-License-Identifier: MIT

package bacnet

import (
	"fmt"
	"sync"
)

// Identifier name maps are hand-reviewed against ANSI/ASHRAE 135-2024 clause
// 21 for the constants exported by this module; ids_standard_names.go names
// the other standard values. Unknown numeric values format as "ObjectType(n)" /
// "PropertyIdentifier(n)" so proprietary IDs remain usable.

// String returns the standard object type name (for example "analog-input"),
// or "ObjectType(n)" for values this module does not name.
func (t ObjectType) String() string {
	if s, ok := objectTypeNames[t]; ok {
		return s
	}
	if s, ok := standardObjectTypeNames[t]; ok {
		return s
	}
	return fmt.Sprintf("ObjectType(%d)", uint16(t))
}

// String returns the standard property name (for example "present-value"),
// or "PropertyIdentifier(n)" for values this module does not name.
func (p PropertyIdentifier) String() string {
	if s, ok := propertyIdentifierNames[p]; ok {
		return s
	}
	if s, ok := standardPropertyIdentifierNames[p]; ok {
		return s
	}
	return fmt.Sprintf("PropertyIdentifier(%d)", uint32(p))
}

var (
	namesOnce        sync.Once
	objectTypeByName map[string]ObjectType
	propertyByName   map[string]PropertyIdentifier
)

// objectTypeAliases are spellings ParseObjectType also takes: joined forms
// of the pattern-value object types that some third-party tables use.
// Clause 21 spells them with hyphens (addendum 135-2008w); String never
// returns an alias.
var objectTypeAliases = map[string]ObjectType{
	"datepattern-value":     41,
	"datetimepattern-value": 43,
	"timepattern-value":     49,
}

func indexNames() {
	objectTypeByName = make(map[string]ObjectType, len(objectTypeNames)+len(standardObjectTypeNames))
	for _, m := range []map[ObjectType]string{objectTypeNames, standardObjectTypeNames} {
		for t, s := range m {
			objectTypeByName[s] = t
		}
	}
	for s, t := range objectTypeAliases {
		objectTypeByName[s] = t
	}
	propertyByName = make(map[string]PropertyIdentifier, len(propertyIdentifierNames)+len(standardPropertyIdentifierNames))
	for _, m := range []map[PropertyIdentifier]string{propertyIdentifierNames, standardPropertyIdentifierNames} {
		for p, s := range m {
			propertyByName[s] = p
		}
	}
}

// ParseObjectType returns the object type a standard name names (the
// inverse of String: "analog-input" is ObjectTypeAnalogInput), and false for
// a name this module does not know. It also takes the joined spellings
// "datepattern-value", "datetimepattern-value" and "timepattern-value" that
// some third-party tables use for object types 41, 43 and 49.
func ParseObjectType(name string) (ObjectType, bool) {
	namesOnce.Do(indexNames)
	t, ok := objectTypeByName[name]
	return t, ok
}

// ParsePropertyIdentifier returns the property identifier a standard name
// names (the inverse of String: "present-value" is PropertyPresentValue), and
// false for a name this module does not know.
func ParsePropertyIdentifier(name string) (PropertyIdentifier, bool) {
	namesOnce.Do(indexNames)
	p, ok := propertyByName[name]
	return p, ok
}

var objectTypeNames = map[ObjectType]string{
	ObjectTypeAnalogInput:       "analog-input",
	ObjectTypeAnalogOutput:      "analog-output",
	ObjectTypeAnalogValue:       "analog-value",
	ObjectTypeBinaryInput:       "binary-input",
	ObjectTypeBinaryOutput:      "binary-output",
	ObjectTypeBinaryValue:       "binary-value",
	ObjectTypeCalendar:          "calendar",
	ObjectTypeCommand:           "command",
	ObjectTypeDevice:            "device",
	ObjectTypeEventEnrollment:   "event-enrollment",
	ObjectTypeFile:              "file",
	ObjectTypeGroup:             "group",
	ObjectTypeMultiStateInput:   "multi-state-input",
	ObjectTypeMultiStateOutput:  "multi-state-output",
	ObjectTypeNotificationClass: "notification-class",
	ObjectTypeSchedule:          "schedule",
	ObjectTypeMultiStateValue:   "multi-state-value",
	ObjectTypeTrendLog:          "trend-log",
	ObjectTypeEventLog:          "event-log",
	ObjectTypeLifeSafetyPoint:   "life-safety-point",
	ObjectTypeLifeSafetyZone:    "life-safety-zone",
	ObjectTypeAccumulator:       "accumulator",
	ObjectTypePulseConverter:    "pulse-converter",
	ObjectTypeTrendLogMultiple:  "trend-log-multiple",
	ObjectTypeAccessDoor:        "access-door",
	ObjectTypeAccessPoint:       "access-point",
	ObjectTypeNetworkPort:       "network-port",
	ObjectTypeAuditLog:          "audit-log",

	ObjectTypeStructuredView:       "structured-view",
	ObjectTypeCharacterStringValue: "characterstring-value",
	ObjectTypeIntegerValue:         "integer-value",
	ObjectTypePositiveIntegerValue: "positive-integer-value",
}

var propertyIdentifierNames = map[PropertyIdentifier]string{
	PropertyObjectIdentifier:             "object-identifier",
	PropertyObjectName:                   "object-name",
	PropertyObjectType:                   "object-type",
	PropertyPresentValue:                 "present-value",
	PropertyPriorityArray:                "priority-array",
	PropertyStatusFlags:                  "status-flags",
	PropertySystemStatus:                 "system-status",
	PropertyVendorName:                   "vendor-name",
	PropertyVendorIdentifier:             "vendor-identifier",
	PropertyModelName:                    "model-name",
	PropertyProtocolVersion:              "protocol-version",
	PropertyProtocolRevision:             "protocol-revision",
	PropertyMaxAPDULength:                "max-apdu-length-accepted",
	PropertySegmentation:                 "segmentation-supported",
	PropertyDescription:                  "description",
	PropertyUnits:                        "units",
	PropertyRelinquishDefault:            "relinquish-default",
	PropertyLogBuffer:                    "log-buffer",
	PropertyObjectList:                   "object-list",
	PropertyPropertyList:                 "property-list",
	PropertyReliability:                  "reliability",
	PropertyEventState:                   "event-state",
	PropertyWeeklySchedule:               "weekly-schedule",
	PropertyExceptionSchedule:            "exception-schedule",
	PropertyScheduleDefault:              "schedule-default",
	PropertyDateList:                     "date-list",
	PropertyRecipientList:                "recipient-list",
	PropertyNetworkType:                  "network-type",
	PropertyIPAddress:                    "ip-address",
	PropertyIPSubnetMask:                 "ip-subnet-mask",
	PropertyBACnetIPUDPPort:              "bacnet-ip-udp-port",
	PropertyAckedTransitions:             "acked-transitions",
	PropertyAckRequired:                  "ack-required",
	PropertyActiveText:                   "active-text",
	PropertyAlarmValue:                   "alarm-value",
	PropertyAlarmValues:                  "alarm-values",
	PropertyFaultValues:                  "fault-values",
	PropertyAPDUSegmentTimeout:           "apdu-segment-timeout",
	PropertyAPDUTimeout:                  "apdu-timeout",
	PropertyApplicationSoftwareVersion:   "application-software-version",
	PropertyArchive:                      "archive",
	PropertyNotificationClass:            "notification-class",
	PropertyCOVIncrement:                 "cov-increment",
	PropertyDaylightSavingsStatus:        "daylight-savings-status",
	PropertyDeadband:                     "deadband",
	PropertyDeviceAddressBinding:         "device-address-binding",
	PropertyEventEnable:                  "event-enable",
	PropertyFileAccessMethod:             "file-access-method",
	PropertyFileSize:                     "file-size",
	PropertyFileType:                     "file-type",
	PropertyFirmwareRevision:             "firmware-revision",
	PropertyHighLimit:                    "high-limit",
	PropertyInactiveText:                 "inactive-text",
	PropertyLimitEnable:                  "limit-enable",
	PropertyLocalDate:                    "local-date",
	PropertyLocalTime:                    "local-time",
	PropertyLocation:                     "location",
	PropertyLowLimit:                     "low-limit",
	PropertyModificationDate:             "modification-date",
	PropertyNotifyType:                   "notify-type",
	PropertyNumberOfAPDURetries:          "number-of-apdu-retries",
	PropertyNumberOfStates:               "number-of-states",
	PropertyOutOfService:                 "out-of-service",
	PropertyPolarity:                     "polarity",
	PropertyPriority:                     "priority",
	PropertyProtocolObjectTypesSupported: "protocol-object-types-supported",
	PropertyProtocolServicesSupported:    "protocol-services-supported",
	PropertyReadOnly:                     "read-only",
	PropertyStateText:                    "state-text",
	PropertyTimeDelay:                    "time-delay",
	PropertyUTCOffset:                    "utc-offset",
	PropertyBufferSize:                   "buffer-size",
	PropertyEventTimeStamps:              "event-time-stamps",
	PropertyEnable:                       "enable",
	PropertyLogInterval:                  "log-interval",
	PropertyRecordCount:                  "record-count",
	PropertyStopWhenFull:                 "stop-when-full",
	PropertyTotalRecordCount:             "total-record-count",
	PropertyActiveCOVSubscriptions:       "active-cov-subscriptions",
	PropertyDatabaseRevision:             "database-revision",
	PropertyMaxSegmentsAccepted:          "max-segments-accepted",
	PropertyLoggingType:                  "logging-type",
	PropertyEventDetectionEnable:         "event-detection-enable",
	PropertySerialNumber:                 "serial-number",
	PropertyCurrentCommandPriority:       "current-command-priority",

	PropertyEffectivePeriod:                "effective-period",
	PropertyListOfObjectPropertyReferences: "list-of-object-property-references",
	PropertyMaxPresValue:                   "max-pres-value",
	PropertyMinPresValue:                   "min-pres-value",
	PropertyPriorityForWriting:             "priority-for-writing",
	PropertyNodeSubtype:                    "node-subtype",
	PropertyNodeType:                       "node-type",
	PropertySubordinateAnnotations:         "subordinate-annotations",
	PropertySubordinateList:                "subordinate-list",

	PropertyLastRestartReason:             "last-restart-reason",
	PropertyRestartNotificationRecipients: "restart-notification-recipients",
	PropertyTimeOfDeviceRestart:           "time-of-device-restart",
}
