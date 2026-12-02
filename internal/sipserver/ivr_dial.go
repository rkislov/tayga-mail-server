package sipserver

import (
	"context"
	"slices"
	"time"
)

const (
	ivrInterdigitTimeout = 1500 * time.Millisecond
	ivrDialAttempts      = 3
)

type ivrDestination struct {
	number string
	direct bool
}

func (v *voiceSession) chooseIVRDestination(menu voiceMenu, voice *tenantVoice, tenantID string, inbound bool) ivrDestination {
	prompt := menu.pcm[v.language]
	direct := inbound && menu.allowsDirectDial()
	if inbound {
		var extensionHelp, operatorHelp []byte
		if direct {
			extensionHelp = voice.announcement(v.language, promptIVRExtension)
		}
		if menu.Options["0"] != "" {
			operatorHelp = voice.announcement(v.language, promptIVROperator)
		}
		prompt = slices.Concat(extensionHelp, operatorHelp, prompt)
	}
	if !direct {
		digit := v.selectDigit(prompt, func(digit byte) bool { return menu.Options[string(digit)] != "" })
		if v.ctx.Err() != nil {
			return ivrDestination{}
		}
		if digit == 0 {
			return ivrDestination{number: menu.TimeoutTo}
		}
		return ivrDestination{number: menu.Options[string(digit)]}
	}

	next := prompt
	for range ivrDialAttempts {
		input := v.readIVRNumber(next, menu.Options, ivrInterdigitTimeout)
		if v.ctx.Err() != nil {
			return ivrDestination{}
		}
		if input == "" {
			return ivrDestination{number: menu.TimeoutTo}
		}
		if target := menu.Options[input]; target != "" {
			return ivrDestination{number: target}
		}
		if validExtension(input) && input != menu.Extension {
			ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
			_, err := v.s.findExtension(ctx, tenantID, input)
			cancel()
			if err == nil {
				return ivrDestination{number: input, direct: true}
			}
		}
		next = slices.Concat(voice.announcement(v.language, promptIVRInvalid), prompt)
	}
	v.play(v.ctx, voice.announcement(v.language, promptIVRInvalid))
	if v.ctx.Err() != nil {
		return ivrDestination{}
	}
	return ivrDestination{number: menu.TimeoutTo}
}

func (v *voiceSession) startIVRPrompt(prompt []byte) (<-chan time.Time, func()) {
	stopDigits := v.listenForRTPDigits()
	ctx, cancel := context.WithCancel(v.ctx)
	done := make(chan struct{})
	go func() { defer close(done); v.play(ctx, prompt) }()
	deadline := time.NewTimer(time.Duration(len(prompt))*time.Second/16000 + 8*time.Second)
	return deadline.C, func() {
		deadline.Stop()
		cancel()
		<-done
		stopDigits()
	}
}

// Numeric keys can also be the first digit of an extension. A short pause
// or a trailing # submits the whole number before routing it.
func (v *voiceSession) readIVRNumber(prompt []byte, options map[string]string, interdigitTimeout time.Duration) string {
	if v.ctx.Err() != nil {
		return ""
	}
	deadline, stop := v.startIVRPrompt(prompt)
	defer stop()
	var gap *time.Timer
	var interdigit <-chan time.Time
	defer func() {
		if gap != nil {
			gap.Stop()
		}
	}()
	var number [maxExtensionDigits + 1]byte
	n := 0
	for {
		select {
		case <-v.ctx.Done():
			return ""
		case <-deadline:
			return ""
		case <-interdigit:
			return string(number[:n])
		case digit := <-v.digits:
			switch digit {
			case '#', '*':
				if n == 0 {
					if options[string(digit)] != "" {
						return string(digit)
					}
					continue
				}
				if digit == '#' {
					return string(number[:n])
				}
				return string(number[:n]) + "*"
			}
			if digit < '0' || digit > '9' || n == len(number) {
				continue
			}
			number[n] = digit
			n++
			deadline = nil
			if gap == nil {
				gap = time.NewTimer(interdigitTimeout)
				interdigit = gap.C
			} else {
				gap.Reset(interdigitTimeout)
			}
		}
	}
}
