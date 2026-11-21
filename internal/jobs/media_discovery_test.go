package jobs

import "testing"

func TestRecordingDiscoveryJobContract(t *testing.T) {
	const class = "ba5b9144-5faa-4e38-a5de-3786fc2100c6"
	msg, err := Decode(19, []byte(`{"kind":"live_media_prepare","operation_key":"`+class+`"}`))
	if err != nil || msg.Kind != "live_media_prepare" || msg.OperationKey != class || msg.ID != 19 {
		t.Fatal("class discovery contract rejected", msg, err)
	}
	for _, body := range []string{
		`{"kind":"live_media_prepare","operation_key":"receipt"}`,
		`{"kind":"live_media_prepare","operation_key":"` + class + `","work":{}}`,
	} {
		if _, err := Decode(19, []byte(body)); err == nil {
			t.Fatal("untrusted discovery contract accepted")
		}
	}
}
