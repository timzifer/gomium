package cef

import (
	"testing"
	"unsafe"
)

// pdfTestKey makes a distinct map key without a real callback struct.
func pdfTestKey() unsafe.Pointer { return unsafe.Pointer(new(byte)) }

func addPdfTestJob(key unsafe.Pointer) *pdfJob {
	job := &pdfJob{done: make(chan bool, 1)}
	pdfPendingLock.Lock()
	pdfPending[key] = job
	pdfPendingLock.Unlock()
	return job
}

func pdfJobPending(key unsafe.Pointer) bool {
	pdfPendingLock.Lock()
	defer pdfPendingLock.Unlock()
	_, ok := pdfPending[key]
	return ok
}

func TestPdfFinishedDelivers(t *testing.T) {
	key := pdfTestKey()
	job := addPdfTestJob(key)
	goPdfPrintFinished(key, 1)
	if ok := <-job.done; !ok {
		t.Fatal("want ok")
	}
	if pdfJobPending(key) {
		t.Fatal("job still pending")
	}
}

func TestPdfAbandonedRunsCleanupWhenCefFinishes(t *testing.T) {
	key := pdfTestKey()
	job := addPdfTestJob(key)
	ran := make(chan struct{})
	abandonPdfJob(key, func() { close(ran) })

	select {
	case <-ran:
		t.Fatal("cleanup ran before CEF finished")
	default:
	}
	goPdfPrintFinished(key, 1)
	<-ran
	select {
	case <-job.done:
		t.Fatal("abandoned job got a delivery")
	default:
	}
}

func TestPdfAbandonedRunsCleanupWhenCallbackReleased(t *testing.T) {
	key := pdfTestKey()
	addPdfTestJob(key)
	ran := make(chan struct{})
	abandonPdfJob(key, func() { close(ran) })
	forgetPdfPending(key)
	<-ran
}

func TestPdfAbandonAfterFinishRunsCleanupAtOnce(t *testing.T) {
	key := pdfTestKey()
	addPdfTestJob(key)
	goPdfPrintFinished(key, 0)
	ran := false
	abandonPdfJob(key, func() { ran = true })
	if !ran {
		t.Fatal("cleanup did not run")
	}
}

func TestPdfReleasedUncalledClosesDone(t *testing.T) {
	key := pdfTestKey()
	job := addPdfTestJob(key)
	forgetPdfPending(key)
	if _, delivered := <-job.done; delivered {
		t.Fatal("want closed channel")
	}
}

func TestPdfOptionsValidate(t *testing.T) {
	cases := []struct {
		name    string
		options PdfPrintOptions
		wantErr bool
	}{
		{"zero value", PdfPrintOptions{}, false},
		{"custom margins", PdfPrintOptions{MarginType: PdfMarginCustom, MarginTop: 1}, false},
		{"negative custom margin", PdfPrintOptions{MarginType: PdfMarginCustom, MarginLeft: -1}, true},
		{"negative margin unused", PdfPrintOptions{MarginType: PdfMarginNone, MarginLeft: -1}, false},
		{"unknown margin type", PdfPrintOptions{MarginType: 7}, true},
	}
	for _, c := range cases {
		if err := c.options.validate(); (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
		}
	}
}
