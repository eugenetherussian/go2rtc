package wyze

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCamerasFromDevicesBaseStation(t *testing.T) {
	// Wyze Cam Outdoor (WVOD1) behind its base station (WVODB1), plus a regular camera.
	const data = `[
		{"mac":"AABBCCDDEE01","enr":"camENR0123456789","nickname":"Outdoor","product_model":"WVOD1","product_type":"Camera",
		 "conn_state":1,"parent_device_mac":"AABBCCDDEE00","parent_device_enr":"baseENR012345678",
		 "device_params":{"p2p_id":"UID00000000000000001","ip":"192.168.200.10","dtls":0,"main_device_dtls":1}},
		{"mac":"AABBCCDDEE00","enr":"baseENR012345678","nickname":"Base","product_model":"WVODB1","product_type":"BaseStation",
		 "conn_state":1,"device_params":{"p2p_id":"UID00000000000000001","ip":"192.168.1.20","dtls":1}},
		{"mac":"AABBCCDDEE02","enr":"v3ENR01234567890","nickname":"Cam v3","product_model":"WYZE_CAKP2JFUS","product_type":"Camera",
		 "conn_state":1,"device_params":{"p2p_id":"UID00000000000000002","ip":"192.168.1.30","dtls":1}}
	]`

	var devices []deviceInfo
	require.NoError(t, json.Unmarshal([]byte(data), &devices))

	cameras := camerasFromDevices(devices)
	require.Len(t, cameras, 2)

	outdoor := cameras[0]
	require.Equal(t, "192.168.1.20", outdoor.IP) // the base station's LAN IP
	require.Equal(t, 1, outdoor.DTLS)            // main_device_dtls
	require.Equal(t, "AABBCCDDEE00", outdoor.ParentMAC)
	require.Equal(t, "baseENR012345678", outdoor.ParentENR)
	require.Equal(t, "camENR0123456789", outdoor.ENR)
	require.Contains(t, string(outdoor.Raw), `"main_device_dtls":1`)

	v3 := cameras[1]
	require.Equal(t, "192.168.1.30", v3.IP)
	require.Empty(t, v3.ParentMAC)
}

func TestCamerasFromDevicesWithoutIP(t *testing.T) {
	// A camera behind a base station may list no IP of its own; one without
	// a base station and without an IP uses another protocol (Gwell).
	const data = `[
		{"mac":"AABBCCDDEE01","enr":"camENR0123456789","product_model":"HL_WCO2","product_type":"Camera",
		 "parent_device_mac":"AABBCCDDEE00",
		 "device_params":{"p2p_id":"UID00000000000000001","ip":"","dtls":0,"main_device_dtls":1}},
		{"mac":"AABBCCDDEE00","enr":"baseENR012345678","product_model":"WVODB1","product_type":"BaseStation",
		 "device_params":{"p2p_id":"UID00000000000000001","ip":"192.168.1.20","dtls":1}},
		{"mac":"AABBCCDDEE03","product_model":"GW_GC1","product_type":"Camera","device_params":{"ip":""}}
	]`

	var devices []deviceInfo
	require.NoError(t, json.Unmarshal([]byte(data), &devices))

	cameras := camerasFromDevices(devices)
	require.Len(t, cameras, 2)
	require.Empty(t, cameras[1].IP) // listed, so that a client can say why it can't be used
	require.Equal(t, "192.168.1.20", cameras[0].IP)
	require.Equal(t, "baseENR012345678", cameras[0].ParentENR) // from the base station itself
}

type roundTrip func(path string, body map[string]any) string

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	var body map[string]any
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return nil, err
	}
	answer := f(req.URL.Path, body)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

func TestRefreshTokens(t *testing.T) {
	c := NewCloudFromTokens(Tokens{Access: "old", Refresh: "refresh1"})
	c.client.Transport = roundTrip(func(path string, body map[string]any) string {
		switch {
		case path == "/app/user/refresh_token" && body["refresh_token"] == "refresh1":
			return `{"code":"1","data":{"access_token":"new","refresh_token":"refresh2"}}`
		case path == "/app/user/refresh_token":
			return `{"code":"2002","msg":"RefreshTokenError"}`
		case body["access_token"] == "new":
			return `{"code":"1","data":{"device_list":[]}}`
		}
		return `{"code":"2001","msg":"AccessTokenError"}`
	})
	_, err := c.GetCameraList()
	require.ErrorIs(t, err, ErrTokenRejected)
	require.NoError(t, c.Refresh())
	require.Equal(t, Tokens{Access: "new", Refresh: "refresh2"}, c.Tokens())
	_, err = c.GetCameraList()
	require.NoError(t, err)
	require.ErrorIs(t, c.Refresh(), ErrTokenRejected)
	require.Equal(t, "new", c.Tokens().Access) // a failed try changes nothing
}

func TestEmptyAnswer(t *testing.T) {
	c := NewCloudFromTokens(Tokens{Access: "a", Refresh: "r"})
	c.client.Transport = roundTrip(func(string, map[string]any) string { return "" })
	_, err := c.GetCameraList()
	for _, err := range []error{err, c.Refresh(), c.Login("me", "secret")} {
		require.ErrorIs(t, err, ErrNoAnswer)
		require.ErrorContains(t, err, "HTTP 200")
	}
}

func TestProperties(t *testing.T) {
	c := NewCloudFromTokens(Tokens{Access: "a"})
	answer := `{"code":"1","data":{"property_list":[{"pid":"P1013","value":"78","ts":1000},{"pid":"P8","value":100,"ts":"2000"},{"pid":"P3","value":null}]}}`
	c.client.Transport = roundTrip(func(path string, body map[string]any) string {
		require.Equal(t, "/app/v2/device/get_property_list", path)
		require.Equal(t, "AA", body["device_mac"])
		require.Equal(t, "WVOD1", body["device_model"])
		return answer
	})
	list, err := c.Properties("AA", "WVOD1")
	require.NoError(t, err)
	require.Equal(t, []Property{{"P1013", "78", time.UnixMilli(1000)}, {"P8", "100", time.UnixMilli(2000)}, {ID: "P3", Value: "null"}}, list)

	answer = `{"code":"2001","msg":"AccessTokenError"}`
	_, err = c.Properties("AA", "WVOD1")
	require.ErrorIs(t, err, ErrTokenRejected)
	answer = ""
	_, err = c.Properties("AA", "WVOD1")
	require.ErrorIs(t, err, ErrNoAnswer)
}
