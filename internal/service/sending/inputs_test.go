package sending

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func attachmentOf(name string, content []byte) domain.Attachment {
	return domain.Attachment{Filename: name, ContentType: "application/octet-stream", Content: base64.StdEncoding.EncodeToString(content), Disposition: "attachment"}
}

// Requirements: SEND-189.
func TestInputsComeBackAsTheyWereSealed(t *testing.T) {
	inputs := testInputs(testRequest())
	inputs.Metadata = domain.MapOfAny{"order": "42"}
	inputs.Attachments = []domain.Attachment{
		attachmentOf("binary.bin", []byte{0, '\n', 0xff, '{', 0}), attachmentOf("empty.txt", nil), attachmentOf("last.txt", []byte("last")),
	}
	sealed, err := SealInputs(inputs, "msg1", testSecret)
	require.NoError(t, err)

	opened, err := openInputs(sealed, "msg1", []string{testSecret})
	require.NoError(t, err)
	assert.Equal(t, inputs, opened)
	for _, column := range []string{sealed.Envelope, sealed.TemplateData, sealed.Attachments} {
		assert.NotContains(t, column, "the-code")
		assert.NotContains(t, column, "last.txt")
	}
}

func TestInputsWithoutAttachmentsStoreNone(t *testing.T) {
	assert.Empty(t, sealedInputs(t, testRequest()).Attachments)
}

// Requirements: SEND-189.
func TestInputsOpenOnlyForTheirRequestAndKey(t *testing.T) {
	inputs := testInputs(testRequest())
	inputs.Attachments = []domain.Attachment{attachmentOf("a.txt", []byte("a"))}
	sealed, err := SealInputs(inputs, "msg1", testSecret)
	require.NoError(t, err)

	_, err = openInputs(sealed, "msg2", []string{testSecret})
	assert.Error(t, err, "another request")
	_, err = openInputs(sealed, "msg1", []string{"another key"})
	assert.Error(t, err, "another key")

	_, err = openInputs(sealed, "msg1", []string{"another key", testSecret})
	assert.NoError(t, err, "a former key")

	swapped := sealed
	swapped.TemplateData = sealed.Attachments
	_, err = openInputs(swapped, "msg1", []string{testSecret})
	assert.Error(t, err, "a column in the place of another")
}

func TestAttachmentsCutShortAreRefused(t *testing.T) {
	text, err := encodeAttachments([]domain.Attachment{attachmentOf("a.txt", []byte("abcdef"))})
	require.NoError(t, err)
	_, err = decodeAttachments(text[:len(text)-1])
	assert.Error(t, err)
}

func TestAttachmentTracesKeepNoContent(t *testing.T) {
	traces, err := attachmentTraces([]domain.Attachment{attachmentOf("a.txt", []byte("abc"))})
	require.NoError(t, err)
	require.Len(t, traces, 1)
	assert.Equal(t, "a.txt", traces[0].Filename)
	assert.EqualValues(t, 3, traces[0].SizeBytes)
	assert.NotEmpty(t, traces[0].Checksum)
}
