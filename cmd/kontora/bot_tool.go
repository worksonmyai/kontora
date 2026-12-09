package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/web"
)

func cmdBotTool() error {
	fs := flag.NewFlagSet("bot-tool", flag.ContinueOnError)
	requestID := fs.String("request-id", "", "retry with the original ID and JSON arguments")
	if err := fs.Parse(os.Args[2:]); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: kontora bot-tool [--request-id ID] OPERATION 'JSON-ARGUMENTS'")
	}
	if *requestID == "" {
		*requestID = rand.Text()
		fmt.Fprintln(os.Stderr, "Bot tool request ID:", *requestID)
	}
	return callBotTool(os.Stdout, os.Getenv("KONTORA_BOT_URL"), os.Getenv("KONTORA_BOT_TOKEN"), web.BotToolRequest{
		Name: fs.Arg(0), RequestID: *requestID, Arguments: fs.Arg(1),
	})
}

func callBotTool(out io.Writer, base, token string, input web.BotToolRequest) error {
	origin, err := url.Parse(base)
	if err != nil || origin.Scheme != "http" || origin.Hostname() == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" || !strings.HasPrefix(token, web.BotTokenPrefix) {
		return errors.New("bot-tool requires a daemon-issued execution credential")
	}
	origin.Path = "/api/bot-tool"
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, origin.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 6 * time.Minute, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var result struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result) == nil && result.Error != "" {
			return errors.New(result.Error)
		}
		return fmt.Errorf("bot tool request failed: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(out, io.LimitReader(resp.Body, 4<<20))
	return err
}
