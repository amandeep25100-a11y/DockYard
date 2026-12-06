package main

import "net/http"

// This program is deliberately invalid: it references an undefined symbol so
// the Go compiler fails during the image build. It exists to demonstrate that
// Dockyard surfaces the real compiler error and preserves the previous
// deployment. Do not "fix" it.
func main() {
	http.HandleFunc("/", handleRequest)
	http.ListenAndServe(":8080", nil)
}
