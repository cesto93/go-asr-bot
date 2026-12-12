package asr

type Engine interface {
	Close()
	Transcribe(pcm []float32) (string, error)
	TranscribeLang(pcm []float32, lang string) (string, error)
	SetLanguage(lang string)
}
