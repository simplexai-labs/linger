package localmodels

import (
	"context"
	"io"
	"net/http"
)

// The transport owns only its request and response, never an updater lock,
// staging file or callback. A late response is discarded even if RoundTrip
// or Body.Read ignores cancellation. Pipe backpressure bounds buffered data.
func doKitRequest(client *http.Client, req *http.Request, limit int64) (*http.Response, error) {
	type result struct {
		response *http.Response
		err      error
	}
	headers := make(chan result)
	ctx := req.Context()
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			select {
			case headers <- result{err: err}:
			case <-ctx.Done():
			}
			return
		}
		body := resp.Body
		defer body.Close()
		reader, writer := io.Pipe()
		resp.Body = reader
		select {
		case headers <- result{response: resp}:
		case <-ctx.Done():
			return
		}
		stop := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
		defer stop()
		_, err = io.Copy(writer, io.LimitReader(body, limit+1))
		_ = writer.CloseWithError(err)
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-headers:
		return r.response, r.err
	}
}
