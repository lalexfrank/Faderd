// faderd-sliders: reads slide potentiometers and prints their positions over
// serial, one line per update, values separated by "|", e.g. "1023|512|0|77|900".
// This is the same format deej uses, so a board flashed with deej's sketch works
// with faderd too.
//
// Wiring, for each slider (linear 10k pots, often sold as "B10K"):
//   one outer pin -> 5V, the other outer pin -> GND, middle (wiper) pin -> an analog input
// If a slider runs backwards, swap its two outer pins, or flip all of them with
// "invert" in faderd's settings.
//
// To use a different number of sliders, edit SLIDER_PINS. faderd picks up the
// count automatically.

const int SLIDER_PINS[] = {A0, A1, A2, A3, A4};
const int NUM_SLIDERS = sizeof(SLIDER_PINS) / sizeof(SLIDER_PINS[0]);

// Must match "Baud rate" in faderd's settings. 9600 matches deej; 115200 makes
// updates faster if you set both sides.
const unsigned long BAUD = 9600;
const unsigned long INTERVAL_MS = 10;

void setup() {
  for (int i = 0; i < NUM_SLIDERS; i++) {
    pinMode(SLIDER_PINS[i], INPUT);
  }
  Serial.begin(BAUD);
}

void loop() {
  for (int i = 0; i < NUM_SLIDERS; i++) {
    if (i > 0) {
      Serial.print('|');
    }
    Serial.print(analogRead(SLIDER_PINS[i]));
  }
  Serial.println();
  delay(INTERVAL_MS);
}
