package store

import (
	"fmt"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
)

type Type string

const (
	Type_Devices  Type = "devices"
	Type_Device   Type = "device"
	Type_Resource Type = "resource"
)

type Subscription struct {
	ID             string // Id
	URL            string // href
	CorrelationID  string // uuid
	Type           Type
	Accept         []string // application/json or application/vnd.ocf+cbor
	EventTypes     events.EventTypes
	DeviceID       string // filled for device and resource events
	Href           string // filled for resource events
	SequenceNumber uint64
	SigningSecret  string
	Initialized    bool // need to send initialize events
	AccessToken    string
	Owner          string // owner of the subscription, taken from the verified token of the request that created it
}

// String returns the subscription without the access token and the signing secret, so it can be logged.
func (s Subscription) String() string {
	return fmt.Sprintf("{ID:%v URL:%v CorrelationID:%v Type:%v Accept:%v EventTypes:%v DeviceID:%v Href:%v SequenceNumber:%v Initialized:%v}",
		s.ID, s.URL, s.CorrelationID, s.Type, s.Accept, s.EventTypes, s.DeviceID, s.Href, s.SequenceNumber, s.Initialized)
}

// GoString returns the same as String, so %#v does not print the secrets either.
func (s Subscription) GoString() string {
	return s.String()
}
