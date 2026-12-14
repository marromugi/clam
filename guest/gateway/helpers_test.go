package gateway

import (
	"bufio"
	"net/http"
)

type httpRequest = http.Request

func readHTTPRequest(br *bufio.Reader) (*http.Request, error) { return http.ReadRequest(br) }
