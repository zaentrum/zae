package instance

import "encoding/json"

// Refusal reads portal-api's refusal, {"error": <case>, "message":
// <sentence>}. Either is "" where the body does not hold it.
func Refusal(body []byte) (name, sentence string) {
	var j struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &j) != nil {
		return "", ""
	}
	return j.Error, j.Message
}

// Said is what a refusal says to a person: its sentence, else its case. "" for
// a body that is no refusal, which is shown as it is.
func Said(body []byte) string {
	name, sentence := Refusal(body)
	if sentence != "" {
		return sentence
	}
	return name
}
