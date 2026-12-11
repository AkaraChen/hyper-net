package hyper

import (
	"encoding/json"
	"io"
	"net/http"
)

type Body struct {
	req *http.Request
	res http.ResponseWriter
}

func (b *Body) Json(data interface{}) error {
	b.res.Header().Set(HeaderContentType, MIMEApplicationJSON)
	return json.NewEncoder(b.res).Encode(data)
}

func (b *Body) Text() (string, error) {
	if b.req == nil || b.req.Body == nil {
		return "", nil
	}
	data, err := io.ReadAll(b.req.Body)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
