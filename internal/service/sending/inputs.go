package sending

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
)

type storedTemplateData struct {
	Data     domain.MapOfAny `json:"data,omitempty"`
	Metadata domain.MapOfAny `json:"metadata,omitempty"`
}

// storedAttachment describes a file, whose content follows the list of them all.
type storedAttachment struct {
	domain.Attachment
	Size int `json:"size"`
}

// inputsKey is what the inputs of a request are bound to: copied onto another request, they
// do not open. Each column has its own.
func inputsKey(requestID, column string) string {
	return "send_request_inputs:" + requestID + ":" + column
}

// sealInputs encrypts the inputs of a request.
func sealInputs(inputs *domain.SendInputs, requestID, secretKey string) (domain.SealedSendInputs, error) {
	var sealed domain.SealedSendInputs
	envelope, err := json.Marshal(inputs.Envelope)
	if err != nil {
		return sealed, fmt.Errorf("failed to encode the envelope: %w", err)
	}
	data, err := json.Marshal(storedTemplateData{Data: inputs.Data, Metadata: inputs.Metadata})
	if err != nil {
		return sealed, fmt.Errorf("failed to encode the template data: %w", err)
	}
	attachments, err := encodeAttachments(inputs.Attachments)
	if err != nil {
		return sealed, err
	}
	if sealed.Envelope, err = crypto.EncryptStringAAD(string(envelope), secretKey, inputsKey(requestID, "envelope")); err != nil {
		return sealed, err
	}
	if sealed.TemplateData, err = crypto.EncryptStringAAD(string(data), secretKey, inputsKey(requestID, "data")); err != nil {
		return sealed, err
	}
	if attachments != "" {
		if sealed.Attachments, err = crypto.EncryptStringAAD(attachments, secretKey, inputsKey(requestID, "attachments")); err != nil {
			return sealed, err
		}
	}
	return sealed, nil
}

// openEnvelope decrypts the envelope alone.
func openEnvelope(sealed, requestID string, keys []string) (domain.SendEnvelope, error) {
	var envelope domain.SendEnvelope
	text, _, err := crypto.DecryptWithKeysAAD(sealed, keys, inputsKey(requestID, "envelope"))
	if err != nil {
		return envelope, fmt.Errorf("failed to open the envelope: %w", err)
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		return envelope, fmt.Errorf("failed to decode the envelope: %w", err)
	}
	return envelope, nil
}

// openInputs decrypts the inputs of a request, with the first of keys that opens them.
func openInputs(sealed domain.SealedSendInputs, requestID string, keys []string) (*domain.SendInputs, error) {
	envelope, err := openEnvelope(sealed.Envelope, requestID, keys)
	if err != nil {
		return nil, err
	}
	text, _, err := crypto.DecryptWithKeysAAD(sealed.TemplateData, keys, inputsKey(requestID, "data"))
	if err != nil {
		return nil, fmt.Errorf("failed to open the template data: %w", err)
	}
	var data storedTemplateData
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return nil, fmt.Errorf("failed to decode the template data: %w", err)
	}
	inputs := &domain.SendInputs{Envelope: envelope, Data: data.Data, Metadata: data.Metadata}
	if sealed.Attachments == "" {
		return inputs, nil
	}
	if text, _, err = crypto.DecryptWithKeysAAD(sealed.Attachments, keys, inputsKey(requestID, "attachments")); err != nil {
		return nil, fmt.Errorf("failed to open the attachments: %w", err)
	}
	inputs.Attachments, err = decodeAttachments(text)
	return inputs, err
}

// encodeAttachments writes the list of the files on one line, then their contents one after
// the other. The encryption already doubles the size: base64 would add a third.
func encodeAttachments(attachments []domain.Attachment) (string, error) {
	if len(attachments) == 0 {
		return "", nil
	}
	list := make([]storedAttachment, len(attachments))
	var contents strings.Builder
	for i, attachment := range attachments {
		content, err := attachment.DecodeContent()
		if err != nil {
			return "", fmt.Errorf("failed to decode the attachment %s: %w", attachment.Filename, err)
		}
		contents.Write(content)
		list[i] = storedAttachment{Attachment: attachment, Size: len(content)}
		list[i].Content = ""
	}
	header, err := json.Marshal(list)
	if err != nil {
		return "", fmt.Errorf("failed to encode the attachments: %w", err)
	}
	return string(header) + "\n" + contents.String(), nil
}

func decodeAttachments(text string) ([]domain.Attachment, error) {
	header, contents, _ := strings.Cut(text, "\n")
	var list []storedAttachment
	if err := json.Unmarshal([]byte(header), &list); err != nil {
		return nil, fmt.Errorf("failed to decode the attachments: %w", err)
	}
	attachments := make([]domain.Attachment, len(list))
	for i, stored := range list {
		if stored.Size < 0 || stored.Size > len(contents) {
			return nil, errors.New("failed to decode the attachments: a content is cut short")
		}
		attachments[i] = stored.Attachment
		attachments[i].Content = base64.StdEncoding.EncodeToString([]byte(contents[:stored.Size]))
		contents = contents[stored.Size:]
	}
	return attachments, nil
}

// attachmentTraces returns what the history of an email keeps of its files.
func attachmentTraces(attachments []domain.Attachment) ([]domain.AttachmentMetadata, error) {
	traces := make([]domain.AttachmentMetadata, 0, len(attachments))
	for i := range attachments {
		content, err := attachments[i].DecodeContent()
		if err != nil {
			return nil, err
		}
		checksum, err := attachments[i].CalculateChecksum()
		if err != nil {
			return nil, err
		}
		trace := attachments[i].ToMetadata(checksum)
		trace.SizeBytes = int64(len(content))
		traces = append(traces, *trace)
	}
	return traces, nil
}
