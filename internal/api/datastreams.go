package api

import (
	"net/url"
	"strconv"
)

// DataStreamValue is one datastream's current value and identity, as
// returned by GET /api/v2/organization/device/datastreams. dataStreamId is
// what the write endpoint needs; pin/label/alias are just for resolving a
// human-readable name (e.g. "Terminal") to that id.
type DataStreamValue struct {
	DataStreamID    int32  `json:"dataStreamId"`
	Pin             string `json:"pin"`
	DataStreamLabel string `json:"dataStreamLabel"`
	DataStreamAlias string `json:"dataStreamAlias"`
}

// ListDeviceDatastreams calls GET /api/v2/organization/device/datastreams.
func (c *Client) ListDeviceDatastreams(deviceID int64) ([]DataStreamValue, error) {
	q := url.Values{"deviceId": {strconv.FormatInt(deviceID, 10)}}
	var resp []DataStreamValue
	if err := c.Get("/api/v2/organization/device/datastreams", q, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// updateDataStreamRequest is the body of POST /organization/device/datastream.
type updateDataStreamRequest struct {
	DeviceID     int64  `json:"deviceId"`
	DataStreamID int32  `json:"dataStreamId"`
	Value        string `json:"value"`
}

// UpdateDeviceDatastream calls POST /api/v1/organization/device/datastream,
// pushing value down to the device (204 on success). Needs ORG_DEVICES_CONTROL.
func (c *Client) UpdateDeviceDatastream(deviceID int64, dataStreamID int32, value string) error {
	req := updateDataStreamRequest{DeviceID: deviceID, DataStreamID: dataStreamID, Value: value}
	return c.Post("/api/v1/organization/device/datastream", nil, req, nil)
}
