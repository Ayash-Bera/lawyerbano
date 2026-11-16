package live

import (
	"bytes"
	"encoding/json"
	"io"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func zoomText(value string, limit int, empty bool) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsRune(value, 0) && (empty || strings.TrimSpace(value) != "")
}

func zoomOpaque(value string, limit int, empty bool) bool {
	if len(value) > limit || !zoomText(value, limit, empty) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func zoomSecret(value string, limit int) bool { return zoomOpaque(value, limit, false) }

func zoomID(value string) bool {
	if value == "me" || len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func zoomMeetingID(value string) bool {
	if value == "" || value[0] < '1' || value[0] > '9' {
		return false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == value
}

func zoomOccurrence(value string) bool {
	if !zoomOpaque(value, 128, false) {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("+/_-=", r)) {
			return false
		}
	}
	return true
}

func zoomEmail(value string) (string, bool) {
	if !zoomText(value, 254, false) || strings.TrimSpace(value) != value {
		return "", false
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Name != "" || parsed.Address != value {
		return "", false
	}
	return strings.ToLower(value), true
}

// Reject duplicate object keys before a later value can replace binding evidence.
func zoomJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > zoomBodyLimit || !utf8.Valid(raw) {
		return nil, ErrValidation
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := zoomJSONValue(d, 0)
	if err != nil {
		return nil, ErrValidation
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrValidation
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, ErrValidation
	}
	return object, nil
}

func zoomTokenEvidence(raw []byte) error {
	fields, err := zoomJSON(raw)
	if err != nil {
		return err
	}
	// The OAuth library decodes these fields with case-insensitive struct matching.
	for key := range fields {
		for _, canonical := range []string{"access_token", "token_type", "refresh_token", "expires_in", "error", "error_description", "error_uri"} {
			if key != canonical && strings.EqualFold(key, canonical) {
				return ErrValidation
			}
		}
	}
	f := zoomFields{values: fields}
	access, kind := f.text("access_token", 8192, true), f.text("token_type", 32, true)
	f.integer("expires_in", true, 1, 3600)
	refresh := f.text("refresh_token", 8192, false)
	if f.err != nil || !zoomSecret(access, 8192) || !strings.EqualFold(kind, "bearer") || refresh != "" {
		return ErrValidation
	}
	return nil
}

func zoomJSONValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, ErrValidation
	}
	token, err := d.Token()
	if err != nil {
		return nil, ErrValidation
	}
	switch delimiter := token.(type) {
	case json.Delim:
		switch delimiter {
		case '{':
			object := make(map[string]any)
			for d.More() {
				keyToken, err := d.Token()
				if err != nil {
					return nil, ErrValidation
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, ErrValidation
				}
				if _, exists := object[key]; exists {
					return nil, ErrValidation
				}
				value, err := zoomJSONValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return nil, ErrValidation
			}
			return object, nil
		case '[':
			array := []any{}
			for d.More() {
				value, err := zoomJSONValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				array = append(array, value)
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return nil, ErrValidation
			}
			return array, nil
		default:
			return nil, ErrValidation
		}
	default:
		return token, nil
	}
}

type zoomFields struct {
	values map[string]any
	err    error
}

func (f *zoomFields) text(key string, limit int, required bool) string {
	value, exists := f.values[key]
	if !exists || value == nil {
		if required {
			f.err = ErrValidation
		}
		return ""
	}
	s, ok := value.(string)
	if !ok || !zoomText(s, limit, !required) {
		f.err = ErrValidation
		return ""
	}
	return s
}

func (f *zoomFields) integer(key string, required bool, minimum, maximum int64) *int {
	value, exists := f.values[key]
	if !exists || value == nil {
		if required {
			f.err = ErrValidation
		}
		return nil
	}
	number, ok := value.(json.Number)
	if !ok {
		f.err = ErrValidation
		return nil
	}
	n, err := strconv.ParseInt(string(number), 10, 64)
	if err != nil || n < minimum || n > maximum {
		f.err = ErrValidation
		return nil
	}
	result := int(n)
	return &result
}

func (f *zoomFields) decimalID(key string) string {
	value, exists := f.values[key]
	if !exists {
		f.err = ErrValidation
		return ""
	}
	var id string
	switch v := value.(type) {
	case json.Number:
		id = string(v)
	case string:
		id = v
	default:
		f.err = ErrValidation
	}
	if !zoomMeetingID(id) {
		f.err = ErrValidation
	}
	return id
}

func (f *zoomFields) boolean(key string) *bool {
	value, exists := f.values[key]
	if !exists || value == nil {
		return nil
	}
	b, ok := value.(bool)
	if !ok {
		f.err = ErrValidation
		return nil
	}
	return &b
}

func (f *zoomFields) object(key string) map[string]any {
	value, exists := f.values[key]
	if !exists || value == nil {
		return nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		f.err = ErrValidation
	}
	return object
}

func (f *zoomFields) timestamp(key string, required bool) *time.Time {
	s := f.text(key, 64, required)
	if s == "" {
		return nil
	}
	value, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || value.IsZero() {
		f.err = ErrValidation
		return nil
	}
	value = value.UTC()
	return &value
}

func zoomHost(fields map[string]any, userID, accountID string) (HostFacts, error) {
	f := zoomFields{values: fields}
	id, account := f.text("id", 128, true), f.text("account_id", 128, true)
	email, valid := zoomEmail(f.text("email", 254, true))
	kind := f.integer("type", true, 1, 99)
	status := f.text("status", 32, true)
	if f.err != nil || id != userID || account != accountID || !valid || kind == nil || (*kind != 1 && *kind != 2 && *kind != 4 && *kind != 99) || (status != "active" && status != "inactive" && status != "pending") {
		return HostFacts{}, ErrValidation
	}
	return HostFacts{UserID: id, AccountID: account, Email: email, Active: status == "active", Licensed: *kind == 2}, nil
}

func zoomHostSettings(facts *HostFacts, fields map[string]any) error {
	f := zoomFields{values: fields}
	feature := zoomFields{values: f.object("feature")}
	recording := zoomFields{values: f.object("recording")}
	facts.Capacity = feature.integer("meeting_capacity", false, 1, 2147483647)
	facts.CloudRecording = recording.boolean("cloud_recording")
	mode := recording.text("auto_recording", 32, false)
	if mode == "cloud" || mode == "none" || mode == "local" {
		on := mode == "cloud"
		facts.AutomaticCloudRecording = &on
	}
	notices := zoomFields{values: recording.object("recording_notification_for_zoom_client")}
	facts.HostConfirmation = notices.boolean("ask_host_to_confirm")
	facts.ParticipantNotice = zoomNotice(notices.text("disclaimer_to_participants", 100, false))
	facts.VoiceNotice = zoomNotice(notices.text("play_voice_prompt", 100, false))
	if f.err != nil || feature.err != nil || recording.err != nil || notices.err != nil {
		return ErrValidation
	}
	return nil
}

func zoomNotice(value string) *bool {
	switch value {
	case "All participants":
		value := true
		return &value
	case "Guest only", "No one":
		value := false
		return &value
	default:
		return nil
	}
}

func zoomMeeting(fields map[string]any) (MeetingSnapshot, error) {
	f := zoomFields{values: fields}
	meeting := MeetingSnapshot{ID: f.decimalID("id"), UUID: f.text("uuid", 128, true), OwnerID: f.text("host_id", 128, true), Topic: f.text("topic", 200, true), Correlation: f.text("agenda", 2000, false), Status: f.text("status", 32, false), Timezone: f.text("timezone", 100, false), Password: f.text("password", 128, false), ObservedAt: time.Now().UTC()}
	kind := f.integer("type", true, 1, 8)
	recurring := kind != nil && (*kind == 3 || *kind == 8)
	start := f.timestamp("start_time", !recurring)
	minimum := int64(1)
	if recurring {
		minimum = 0
	}
	duration := f.integer("duration", !recurring, minimum, 1440)
	if kind != nil {
		meeting.Type = *kind
	}
	if start != nil {
		meeting.StartsAt = *start
	}
	if duration != nil {
		meeting.DurationMinutes = *duration
	}
	s := zoomFields{values: f.object("settings")}
	meeting.Settings.UsePMI = s.boolean("use_pmi")
	meeting.Settings.JoinBeforeHost = s.boolean("join_before_host")
	meeting.Settings.ApprovalType = s.integer("approval_type", false, 0, 2)
	if value, exists := s.values["auto_recording"]; exists && value != nil {
		mode := s.text("auto_recording", 32, true)
		meeting.Settings.AutoRecording = &mode
	}
	meeting.Settings.RegistrantNotifications = s.boolean("registrants_email_notification")
	meeting.Settings.RegistrantConfirmation = s.boolean("registrants_confirmation_email")
	meeting.Settings.AlternativeHostNotifications = s.boolean("alternative_hosts_email_notification")
	if value, exists := s.values["alternative_hosts"]; exists && value != nil {
		text := s.text("alternative_hosts", 4096, false)
		meeting.Settings.AlternativeHosts = []string{}
		if text != "" {
			seen := make(map[string]bool)
			for _, id := range strings.Split(text, ";") {
				_, email := zoomEmail(id)
				if (!zoomID(id) && !email) || seen[id] || len(meeting.Settings.AlternativeHosts) >= 100 {
					s.err = ErrValidation
					break
				}
				seen[id] = true
				meeting.Settings.AlternativeHosts = append(meeting.Settings.AlternativeHosts, id)
			}
		}
	}
	if f.err != nil || s.err != nil || !zoomID(meeting.OwnerID) || !zoomOccurrence(meeting.UUID) || (meeting.Type != 1 && meeting.Type != 2 && meeting.Type != 3 && meeting.Type != 8) {
		return MeetingSnapshot{}, ErrValidation
	}
	return meeting, nil
}

func zoomPage(fields map[string]any, key, previous string) ([]map[string]any, string, error) {
	value, exists := fields["next_page_token"]
	token, ok := value.(string)
	if !exists || !ok || !zoomOpaque(token, 4096, true) || (token != "" && token == previous) {
		return nil, "", ErrValidation
	}
	array, ok := fields[key].([]any)
	if !ok || len(array) > MaximumPageSize {
		return nil, "", ErrValidation
	}
	f := zoomFields{values: fields}
	pageSize := f.integer("page_size", false, 0, 100)
	total := f.integer("total_records", false, 0, 2147483647)
	pages := f.integer("page_count", false, 0, 2147483647)
	if f.err != nil || (pageSize != nil && *pageSize < len(array)) {
		return nil, "", ErrValidation
	}
	if total != nil {
		if *total < len(array) || (previous == "" && token == "" && *total != len(array)) || (token != "" && *total <= len(array)) {
			return nil, "", ErrValidation
		}
	}
	if pages != nil {
		if (*pages == 0 && (len(array) > 0 || previous != "" || token != "")) || (*pages == 1 && (previous != "" || token != "")) || (*pages > 1 && previous == "" && token == "") {
			return nil, "", ErrValidation
		}
	}
	items := make([]map[string]any, 0, len(array))
	for _, value := range array {
		object, ok := value.(map[string]any)
		if !ok {
			return nil, "", ErrValidation
		}
		items = append(items, object)
	}
	return items, token, nil
}

func zoomRegistrantStatus(status string) bool {
	return status == "approved" || status == "pending" || status == "denied"
}

func zoomRegistrant(fields map[string]any, meetingID string) (Registrant, error) {
	f := zoomFields{values: fields}
	registrant := Registrant{MeetingID: meetingID, ID: f.text("id", 128, true), FirstName: f.text("first_name", 64, false), LastName: f.text("last_name", 64, false), Status: f.text("status", 32, true), ObservedAt: time.Now().UTC()}
	email, valid := zoomEmail(f.text("email", 254, true))
	registrant.Email = email
	if _, present := fields["meeting_id"]; present && f.decimalID("meeting_id") != meetingID {
		f.err = ErrValidation
	}
	if f.err != nil || !zoomID(registrant.ID) || !valid || !zoomRegistrantStatus(registrant.Status) {
		return Registrant{}, ErrValidation
	}
	if registrant.Status == "approved" {
		raw := f.text("join_url", 16384, true)
		token, err := zoomRegistrantToken(raw, meetingID)
		if f.err != nil || err != nil {
			return Registrant{}, ErrValidation
		}
		registrant.Token = token
	}
	return registrant, nil
}

func zoomRegistrantToken(raw, meetingID string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") || u.Port() != "" || u.Opaque != "" || u.Host != u.Hostname() {
		return "", ErrValidation
	}
	if !zoomMeetingID(meetingID) || (u.EscapedPath() != "/j/"+meetingID && u.EscapedPath() != "/w/"+meetingID) {
		return "", ErrValidation
	}
	host := u.Hostname()
	if host != "zoom.us" && !strings.HasSuffix(host, ".zoom.us") {
		return "", ErrValidation
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", ErrValidation
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return "", ErrValidation
			}
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", ErrValidation
	}
	for _, values := range query {
		if len(values) != 1 {
			return "", ErrValidation
		}
	}
	token := query.Get("tk")
	if !zoomSecret(token, 8192) {
		return "", ErrValidation
	}
	return token, nil
}

func zoomParticipant(fields map[string]any, occurrence string) (ParticipantObservation, error) {
	f := zoomFields{values: fields}
	participant := ParticipantObservation{OccurrenceID: occurrence, UserID: f.text("user_id", 128, false), RegistrantID: f.text("registrant_id", 128, false), ParticipantUUID: f.text("participant_user_id", 128, false), JoinedAt: f.timestamp("join_time", false), LeftAt: f.timestamp("leave_time", false)}
	if email := f.text("user_email", 254, false); email != "" {
		normalized, valid := zoomEmail(email)
		if !valid {
			f.err = ErrValidation
		} else {
			participant.Email = normalized
		}
	}
	for _, value := range []string{participant.UserID, participant.RegistrantID, participant.ParticipantUUID} {
		if value != "" && !zoomOpaque(value, 128, false) {
			f.err = ErrValidation
		}
	}
	if value, present := fields["uuid"]; present && value != occurrence {
		f.err = ErrValidation
	}
	if f.err != nil || (participant.JoinedAt != nil && participant.LeftAt != nil && participant.LeftAt.Before(*participant.JoinedAt)) {
		return ParticipantObservation{}, ErrValidation
	}
	return participant, nil
}
