package wyze

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/core"
)

const (
	baseURLAuth = "https://auth-prod.api.wyze.com"
	baseURLAPI  = "https://api.wyzecam.com"
	appName     = "com.hualai.WyzeCam"
	appVersion  = "2.50.0"
)

type Cloud struct {
	client  *http.Client
	apiKey  string
	keyID   string
	tokens  Tokens
	phoneID string
	cameras []*Camera
}

// Tokens are what a login returns. With them, the account can be used later
// without the password.
type Tokens struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh"` // renews both tokens, see Cloud.Refresh
}

// ErrTokenRejected means that a token has expired or is no longer valid.
var ErrTokenRejected = errors.New("wyze: token rejected")

// ErrNoAnswer means that Wyze's servers refused a request without saying why. The
// same request often works a few seconds later.
var ErrNoAnswer = errors.New("wyze: empty answer")

func readBody(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(resp.Body)
	if err == nil && len(body) == 0 {
		err = fmt.Errorf("%w (HTTP %d)", ErrNoAnswer, resp.StatusCode)
	}
	return body, err
}

type Camera struct {
	MAC          string `json:"mac"`
	P2PID        string `json:"p2p_id"`
	ENR          string `json:"enr"`
	IP           string `json:"ip"`
	Nickname     string `json:"nickname"`
	ProductModel string `json:"product_model"`
	ProductType  string `json:"product_type"`
	DTLS         int    `json:"dtls"`
	FirmwareVer  string `json:"firmware_ver"`
	IsOnline     bool   `json:"is_online"`

	// Set for cameras behind a base station (e.g. Wyze Cam Outdoor). IP is then the base station's.
	ParentMAC string `json:"parent_mac,omitempty"`
	ParentENR string `json:"parent_enr,omitempty"`

	// Raw is everything Wyze lists about the camera, keys included. What there is
	// depends on the model, for example the battery level in device_params.
	Raw json.RawMessage `json:"-"`
}

type deviceListResponse struct {
	Code string `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		DeviceList []deviceInfo `json:"device_list"`
	} `json:"data"`
}

type deviceInfo struct {
	MAC          string       `json:"mac"`
	ENR          string       `json:"enr"`
	Nickname     string       `json:"nickname"`
	ProductModel string       `json:"product_model"`
	ProductType  string       `json:"product_type"`
	FirmwareVer  string       `json:"firmware_ver"`
	ConnState    int          `json:"conn_state"`
	DeviceParams deviceParams `json:"device_params"`

	ParentDeviceMAC string `json:"parent_device_mac"`
	ParentDeviceENR string `json:"parent_device_enr"`

	raw json.RawMessage
}

func (d *deviceInfo) UnmarshalJSON(b []byte) error {
	type plain deviceInfo // without this method
	if err := json.Unmarshal(b, (*plain)(d)); err != nil {
		return err
	}
	d.raw = bytes.Clone(b)
	return nil
}

type deviceParams struct {
	P2PID          string `json:"p2p_id"`
	P2PType        int    `json:"p2p_type"`
	IP             string `json:"ip"`
	DTLS           int    `json:"dtls"`
	MainDeviceDTLS int    `json:"main_device_dtls"`
}

type p2pInfoResponse struct {
	Code string         `json:"code"`
	Msg  string         `json:"msg"`
	Data map[string]any `json:"data"`
}

type loginResponse struct {
	AccessToken    string   `json:"access_token"`
	RefreshToken   string   `json:"refresh_token"`
	UserID         string   `json:"user_id"`
	MFAOptions     []string `json:"mfa_options"`
	SMSSessionID   string   `json:"sms_session_id"`
	EmailSessionID string   `json:"email_session_id"`
}

func NewCloud(apiKey, keyID string) *Cloud {
	return &Cloud{
		client:  &http.Client{Timeout: 30 * time.Second},
		phoneID: generatePhoneID(),
		apiKey:  apiKey,
		keyID:   keyID,
	}
}

// NewCloudFromTokens continues an earlier login.
func NewCloudFromTokens(tokens Tokens) *Cloud {
	c := NewCloud("", "")
	c.tokens = tokens
	return c
}

func (c *Cloud) Tokens() Tokens { return c.tokens }

// Refresh replaces both tokens. The old ones may stop working.
func (c *Cloud) Refresh() error {
	jsonData, _ := json.Marshal(map[string]any{
		"refresh_token":     c.tokens.Refresh,
		"phone_id":          c.phoneID,
		"app_name":          appName,
		"app_ver":           appName + "___" + appVersion,
		"app_version":       appVersion,
		"phone_system_type": 1,
		"sc":                "9f275790cab94a72bd206c8876429f3c",
		"sv":                "9d74946e652647e9b6c9d59326aef104",
		"ts":                time.Now().UnixMilli(),
	})
	req, err := http.NewRequest("POST", baseURLAPI+"/app/user/refresh_token", strings.NewReader(string(jsonData)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := readBody(resp)
	if err != nil {
		return err
	}

	var result struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("wyze: failed to parse token response: %w", err)
	}
	if err = codeError(result.Code, result.Msg); err != nil {
		return err
	}
	if result.Data.AccessToken == "" {
		return errors.New("wyze: no access token in response")
	}
	c.tokens.Access = result.Data.AccessToken
	if result.Data.RefreshToken != "" {
		c.tokens.Refresh = result.Data.RefreshToken
	}
	return nil
}

// codeError is the error for an answer's code, or nil.
func codeError(code, msg string) error {
	switch code {
	case "1":
		return nil
	case "2001", "2002": // access token, refresh token
		return fmt.Errorf("%w: %s - %s", ErrTokenRejected, code, msg)
	}
	return fmt.Errorf("wyze: API error: %s - %s", code, msg)
}

func (c *Cloud) Login(email, password string) error {
	payload := map[string]string{
		"email":    strings.TrimSpace(email),
		"password": hashPassword(password),
	}

	jsonData, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", baseURLAuth+"/api/user/login", strings.NewReader(string(jsonData)))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Apikey", c.apiKey)
	req.Header.Set("Keyid", c.keyID)
	req.Header.Set("User-Agent", "go2rtc")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := readBody(resp)
	if err != nil {
		return err
	}

	var errResp apiError
	_ = json.Unmarshal(body, &errResp)
	if errResp.hasError() {
		return fmt.Errorf("wyze: login failed (code %s): %s", errResp.code(), errResp.message())
	}

	var result loginResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("wyze: failed to parse login response: %w", err)
	}

	if len(result.MFAOptions) > 0 {
		return &AuthError{
			Message:  "MFA required",
			NeedsMFA: true,
			MFAType:  strings.Join(result.MFAOptions, ","),
		}
	}

	if result.AccessToken == "" {
		return errors.New("wyze: no access token in response")
	}

	c.tokens = Tokens{Access: result.AccessToken, Refresh: result.RefreshToken}

	return nil
}

func (c *Cloud) GetCameraList() ([]*Camera, error) {
	payload := map[string]any{
		"access_token":      c.tokens.Access,
		"phone_id":          c.phoneID,
		"app_name":          appName,
		"app_ver":           appName + "___" + appVersion,
		"app_version":       appVersion,
		"phone_system_type": 1,
		"sc":                "9f275790cab94a72bd206c8876429f3c",
		"sv":                "9d74946e652647e9b6c9d59326aef104",
		"ts":                time.Now().UnixMilli(),
	}

	jsonData, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", baseURLAPI+"/app/v2/home_page/get_object_list", strings.NewReader(string(jsonData)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := readBody(resp)
	if err != nil {
		return nil, err
	}

	var result deviceListResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("wyze: failed to parse device list: %w", err)
	}

	if err := codeError(result.Code, result.Msg); err != nil {
		return nil, err
	}

	c.cameras = camerasFromDevices(result.Data.DeviceList)

	return c.cameras, nil
}

func camerasFromDevices(devices []deviceInfo) []*Camera {
	byMAC := make(map[string]*deviceInfo, len(devices))
	for i := range devices {
		byMAC[strings.ToUpper(devices[i].MAC)] = &devices[i]
	}

	var cameras []*Camera
	for _, dev := range devices {
		if dev.ProductType != "Camera" {
			continue
		}
		cam := &Camera{
			MAC:          dev.MAC,
			P2PID:        dev.DeviceParams.P2PID,
			ENR:          dev.ENR,
			IP:           dev.DeviceParams.IP,
			Nickname:     dev.Nickname,
			ProductModel: dev.ProductModel,
			ProductType:  dev.ProductType,
			DTLS:         dev.DeviceParams.DTLS,
			FirmwareVer:  dev.FirmwareVer,
			IsOnline:     dev.ConnState == 1,
			Raw:          dev.raw,
		}

		// A camera behind a base station (e.g. Wyze Cam Outdoor) is on the base's own Wi-Fi.
		// Connect to the base station: it shares the camera's UID and terminates DTLS.
		if parent := byMAC[strings.ToUpper(dev.ParentDeviceMAC)]; dev.ParentDeviceMAC != "" && parent != nil && parent.DeviceParams.IP != "" {
			cam.IP = parent.DeviceParams.IP
			cam.DTLS = dev.DeviceParams.MainDeviceDTLS
			cam.ParentMAC = parent.MAC
			cam.ParentENR = dev.ParentDeviceENR
			if cam.ParentENR == "" {
				cam.ParentENR = parent.ENR
			}
		}

		if cam.IP == "" {
			continue // skip cameras without IP (gwell protocol)
		}

		cameras = append(cameras, cam)
	}

	return cameras
}

func (c *Cloud) GetCamera(id string) (*Camera, error) {
	if c.cameras == nil {
		if _, err := c.GetCameraList(); err != nil {
			return nil, err
		}
	}

	id = strings.ToUpper(id)
	for _, cam := range c.cameras {
		if strings.ToUpper(cam.MAC) == id || strings.EqualFold(cam.Nickname, id) {
			return cam, nil
		}
	}

	return nil, fmt.Errorf("wyze: camera not found: %s", id)
}

func (c *Cloud) GetP2PInfo(mac string) (map[string]any, error) {
	payload := map[string]any{
		"access_token":      c.tokens.Access,
		"phone_id":          c.phoneID,
		"device_mac":        mac,
		"app_name":          appName,
		"app_ver":           appName + "___" + appVersion,
		"app_version":       appVersion,
		"phone_system_type": 1,
		"sc":                "9f275790cab94a72bd206c8876429f3c",
		"sv":                "9d74946e652647e9b6c9d59326aef104",
		"ts":                time.Now().UnixMilli(),
	}

	jsonData, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", baseURLAPI+"/app/v2/device/get_iotc_info", strings.NewReader(string(jsonData)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := readBody(resp)
	if err != nil {
		return nil, err
	}

	var result p2pInfoResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	if result.Code != "1" {
		return nil, fmt.Errorf("wyze: API error: %s - %s", result.Code, result.Msg)
	}

	return result.Data, nil
}

// Property is a value that Wyze's servers keep about a device. ID is, for example,
// P1013 for the Wi-Fi signal in percent. Which there are depends on the model.
type Property struct {
	ID    string
	Value string
	Time  time.Time // when the device reported it; zero if unknown
}

// Properties asks Wyze's servers, not the camera, so it doesn't wake one with a
// battery. The values can be weeks old.
func (c *Cloud) Properties(mac, model string) ([]Property, error) {
	jsonData, _ := json.Marshal(map[string]any{
		"access_token":      c.tokens.Access,
		"phone_id":          c.phoneID,
		"device_mac":        mac,
		"device_model":      model,
		"target_pid_list":   []string{}, // all
		"app_name":          appName,
		"app_ver":           appName + "___" + appVersion,
		"app_version":       appVersion,
		"phone_system_type": 1,
		"sc":                "9f275790cab94a72bd206c8876429f3c",
		"sv":                "1df2807c63254e16a06213323fe8dec8",
		"ts":                time.Now().UnixMilli(),
	})
	resp, err := c.client.Post(baseURLAPI+"/app/v2/device/get_property_list", "application/json", bytes.NewReader(jsonData))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := readBody(resp)
	if err != nil {
		return nil, err
	}

	var result struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			List []struct {
				ID    string          `json:"pid"`
				Value json.RawMessage `json:"value"`
				Time  json.RawMessage `json:"ts"` // in ms
			} `json:"property_list"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("wyze: failed to parse properties: %w", err)
	}
	if err = codeError(result.Code, result.Msg); err != nil {
		return nil, err
	}

	var list []Property
	for _, item := range result.Data.List {
		p := Property{ID: item.ID, Value: strings.Trim(string(item.Value), `"`)}
		if ms, _ := strconv.ParseInt(strings.Trim(string(item.Time), `"`), 10, 64); ms > 0 {
			p.Time = time.UnixMilli(ms)
		}
		list = append(list, p)
	}
	return list, nil
}

type apiError struct {
	Code        string `json:"code"`
	ErrorCode   int    `json:"errorCode"`
	Msg         string `json:"msg"`
	Description string `json:"description"`
}

func (e *apiError) hasError() bool {
	if e.Code == "1" || e.Code == "0" {
		return false
	}
	if e.Code == "" && e.ErrorCode == 0 {
		return false
	}
	return e.Code != "" || e.ErrorCode != 0
}

func (e *apiError) message() string {
	if e.Msg != "" {
		return e.Msg
	}
	return e.Description
}

func (e *apiError) code() string {
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("%d", e.ErrorCode)
}

type AuthError struct {
	Message  string `json:"message"`
	NeedsMFA bool   `json:"needs_mfa,omitempty"`
	MFAType  string `json:"mfa_type,omitempty"`
}

func (e *AuthError) Error() string {
	return e.Message
}

func generatePhoneID() string {
	return core.RandString(16, 16) // 16 hex chars
}

func hashPassword(password string) string {
	encoded := strings.TrimSpace(password)
	if strings.HasPrefix(strings.ToLower(encoded), "md5:") {
		return encoded[4:]
	}
	for range 3 {
		hash := md5.Sum([]byte(encoded))
		encoded = hex.EncodeToString(hash[:])
	}
	return encoded
}
