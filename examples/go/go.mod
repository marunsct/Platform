module github.com/marunsct/Platform/examples/go

go 1.26.0

require github.com/marunsct/Platform/sdk/go v0.0.0

// the SDK of this checkout, until it is published; in your own app: go get github.com/marunsct/Platform/sdk/go
replace github.com/marunsct/Platform/sdk/go => ../../sdk/go
