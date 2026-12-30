// Package ir defines the ordered intermediate representation shared by
// protocol codecs and operation converters.
//
// Start with request.go for messages and parts, response.go for normalized
// outputs, and event.go for stream boundaries.
//
// Image and search operations use image.go and search.go. Sequencing and
// aggregation live in sequencer.go and accumulator.go. Validation, usage and
// semantic accounting live in validate.go, usage.go, essence.go and loss.go.
package ir
