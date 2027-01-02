import { test } from "node:test";
import assert from "node:assert/strict";
import { amount, availableUnits, clip, currency, currencyConversion, formatForDisplay, multiply, parseRate, ratesPath, ReadError, roundedNumber, unit, unitConversion } from "../src/model.ts";
import { CurrencyService } from "../src/service.ts";
import { encodeState, initialState, page, readState, transition } from "../src/page.tsx";
import { Renderer } from "@persona/extension/ui";

test("ECB rate parsing requires the requested pair, a real date and a bounded positive rate", () => {
  const rate = parseRate([{ date: "2026-11-10", base: "USD", quote: "CNY", rate: 6.6703 }], "USD", "CNY", 1000);
  assert.deepEqual(rate, { base: "USD", quote: "CNY", rate: "6.6703", date: "2026-11-10", at: 1000 });
  assert.equal(currencyConversion("12.5", rate).result, "83.37875");
  assert.equal(ratesPath("USD", "CNY"), "/v2/providers/ecb/rates?base=usd&quotes=cny");
  for (const value of [
    [], [{ date: "2026-11-10", base: "USD", quote: "CNY", rate: 0 }],
    [{ date: "2026-11-10", base: "EUR", quote: "CNY", rate: 1 }],
    [{ date: "not-a-date", base: "USD", quote: "CNY", rate: 1 }],
    [{ date: "2026-02-29", base: "USD", quote: "CNY", rate: 1 }],
    [{ date: "2026-11-10", base: "USD", quote: "CNY", rate: "1e10" }],
    { date: "2026-11-10", base: "USD", quote: "CNY", rate: 1 },
  ]) assert.throws(() => parseRate(value, "USD", "CNY", 0), ReadError);
});

test("currency codes and amounts are validated without accepting exponential or unsafe input", () => {
  assert.equal(currency(" usd "), "USD");
  for (const value of ["BTC", "US", "USD\n", "", 1]) assert.throws(() => currency(value), ReadError);
  assert.equal(amount("001.2300"), "1.2300");
  for (const value of ["", "-1", "1e3", "NaN", "1.2.3", "1\n", "1.1234567890123456789"]) assert.throws(() => amount(value), ReadError);
});

test("decimal multiplication does not introduce binary floating-point rounding", () => {
  assert.equal(multiply("0.1", "0.2"), "0.02");
  assert.equal(multiply("19.99", "6.6703"), "133.339297");
  assert.equal(multiply("0.000000000000000001", "1000000000000000000"), "1");
});

test("local conversions cover common units and temperature offsets", () => {
  assert.equal(unitConversion("1", "mi", "km").result, "1.609344");
  assert.equal(unitConversion("1", "lb", "kg").result, "0.45359237");
  assert.equal(unitConversion("32", "F", "C").result, "0");
  assert.equal(unitConversion("100", "C", "F").result, "212");
  assert.equal(unitConversion("0", "C", "K").result, "273.15");
  assert.equal(unitConversion("1", "GiB", "MiB").result, "1024");
  assert.equal(unitConversion("1", "GB", "MB").result, "1000");
  assert.equal(unitConversion("2", "week", "d").result, "14");
  assert.equal(unit("英尺").symbol, "ft");
  assert.equal(availableUnits("length").includes("mi"), true);
  assert.throws(() => unitConversion("1", "kg", "m"), ReadError);
  assert.throws(() => unitConversion("1", "BTC", "USD"), ReadError);
});

test("temperature captions convert one source degree and signed input stays above absolute zero", () => {
  assert.equal(unitConversion("100", "C", "F").inverse, "33.8");
  assert.equal(unitConversion("212", "F", "C").inverse, "-17.222222222222222222");
  assert.equal(unitConversion("0", "C", "K").inverse, "274.15");
  assert.equal(unitConversion("0", "K", "C").inverse, "-272.15");
  assert.equal(unitConversion("-10", "C", "F").result, "14");
  assert.equal(unitConversion("-40", "F", "C").result, "-40");
  assert.equal(unitConversion(-40, "F", "C").result, "-40");
  assert.equal(unitConversion("-0", "C", "F").amount, "0");
  assert.equal(unitConversion("-273.15", "C", "K").result, "0");
  assert.equal(unitConversion("-459.67", "F", "K").result, "0");
  for (const [value, from] of [["-273.16", "C"], ["-459.68", "F"], ["-0.01", "K"], ["-1", "K"]]) {
    assert.throws(() => unitConversion(value, from, "C"), (error: unknown) => error instanceof ReadError && error.code === "invalid", `${value} ${from}`);
  }
  for (const value of ["-", "--1", "- 1", "-1e3"]) assert.throws(() => unitConversion(value, "C", "F"), ReadError, value);
  for (const [from, to] of [["km", "mi"], ["kg", "lb"], ["GB", "MB"]]) {
    assert.throws(() => unitConversion("-1", from, to), (error: unknown) => error instanceof ReadError && error.code === "invalid", from);
  }
  assert.throws(() => amount("-1"), ReadError);
});

test("state only permits validated conversion targets and local unit selections", () => {
  assert.deepEqual(readState(undefined), initialState);
  const searched = transition(initialState, "convert", { amount: "100", from: "usd", to: "cny" });
  assert.equal(searched.converted, true);
  assert.equal(readState(encodeState(searched)).from, "USD");
  const local = transition(transition(initialState, "mode:units"), "convert", { amount: "2", from: "km", to: "mi" });
  assert.equal(local.converted, true);
  assert.equal(readState(encodeState(local)).from, "km");
  for (const values of [{ amount: "-1", from: "USD", to: "CNY" }, { amount: "1", from: "USD\n", to: "CNY" }, { amount: "1", from: "BTC", to: "CNY" }, { amount: "1", from: "USD", to: "CNY", extra: "ignored" }]) {
    assert.equal(transition(initialState, "convert", values).converted, values.extra === "ignored");
  }
  assert.equal(readState('{"mode":"units","amount":"1","from":"kg","to":"m","dimension":"length","converted":true}').converted, false);
  assert.equal(transition(initialState, "unknown", { from: "BTC" }).converted, false);
});

test("mode and dimension switches reset incompatible negative amounts while preserving valid carried amounts", () => {
  const negCelsius = transition(transition(initialState, "mode:units"), "convert", { amount: "-10", from: "C", to: "F" });
  assert.deepEqual(negCelsius, { mode: "units", amount: "-10", from: "°C", to: "°F", dimension: "temperature", converted: true });

  const toMass = transition(negCelsius, "dimension:mass");
  assert.deepEqual(toMass, { mode: "units", amount: "1", from: "kg", to: "lb", dimension: "mass", converted: false });
  assert.deepEqual(readState(encodeState(toMass)), toMass);

  const toCurrency = transition(negCelsius, "mode:currency");
  assert.deepEqual(toCurrency, { mode: "currency", amount: "1", from: "USD", to: "CNY", dimension: "length", converted: false });
  assert.deepEqual(readState(encodeState(toCurrency)), toCurrency);

  const tabCurrency = transition(negCelsius, "tab", { tab: "currency" });
  assert.deepEqual(tabCurrency, toCurrency);
  assert.deepEqual(readState(encodeState(tabCurrency)), tabCurrency);

  const toUnits = transition(negCelsius, "mode:units");
  assert.deepEqual(toUnits, { mode: "units", amount: "1", from: "km", to: "mi", dimension: "length", converted: false });
  assert.deepEqual(readState(encodeState(toUnits)), toUnits);

  const tabUnits = transition(negCelsius, "tab", { tab: "units" });
  assert.deepEqual(tabUnits, toUnits);
  assert.deepEqual(readState(encodeState(tabUnits)), tabUnits);

  // Valid negative Celsius still fits the default temperature target (°C -> °F).
  const toTempFromCelsius = transition(negCelsius, "dimension:temperature");
  assert.deepEqual(toTempFromCelsius, { mode: "units", amount: "-10", from: "°C", to: "°F", dimension: "temperature", converted: false });
  assert.deepEqual(readState(encodeState(toTempFromCelsius)), toTempFromCelsius);

  // -400 °F is above absolute zero, but -400 °C is below absolute zero (-273.15 °C).
  const coldFahrenheit = transition(transition(initialState, "mode:units"), "convert", { amount: "-400", from: "F", to: "C" });
  assert.deepEqual(coldFahrenheit, { mode: "units", amount: "-400", from: "°F", to: "°C", dimension: "temperature", converted: true });
  const toTempFromColdF = transition(coldFahrenheit, "dimension:temperature");
  assert.deepEqual(toTempFromColdF, { mode: "units", amount: "1", from: "°C", to: "°F", dimension: "temperature", converted: false });
  assert.deepEqual(readState(encodeState(toTempFromColdF)), toTempFromColdF);

  // Non-negative amounts are preserved across mode and dimension switches.
  const posCelsius = transition(transition(initialState, "mode:units"), "convert", { amount: "25", from: "C", to: "F" });
  assert.deepEqual(transition(posCelsius, "dimension:mass"), { mode: "units", amount: "25", from: "kg", to: "lb", dimension: "mass", converted: false });
  assert.deepEqual(transition(posCelsius, "mode:currency"), { mode: "currency", amount: "25", from: "USD", to: "CNY", dimension: "length", converted: false });
  assert.deepEqual(transition(posCelsius, "mode:units"), { mode: "units", amount: "25", from: "km", to: "mi", dimension: "length", converted: false });

  // Negative inputs remain rejected for non-temperature units.
  assert.equal(transition(toMass, "convert", { amount: "-2", from: "kg", to: "lb" }), toMass);
});

test("zero fractional rates are rejected, terminating decimals round half-up, and display/clip/page handle edge cases", () => {
  // Zero exchange rates with fractional zeros must be rejected.
  for (const zero of ["0.0", "0.00", "00.000000"]) {
    assert.throws(
      () => parseRate([{ date: "2026-11-10", base: "USD", quote: "CNY", rate: zero }], "USD", "CNY", 0),
      (error: unknown) => error instanceof ReadError && error.code === "bad_answer",
      zero,
    );
  }

  // Non-recurring terminating decimals must round half-up instead of truncating.
  assert.equal(roundedNumber("1.1234567", 6), "1.123457");
  assert.equal(roundedNumber("1.1234565", 6), "1.123457");
  assert.equal(roundedNumber("0.9999999", 6), "1");
  assert.equal(roundedNumber("-0.0000004", 6), "0");

  // formatForDisplay must not throw on invalid locale.
  assert.doesNotThrow(() => formatForDisplay("1234.5678909", "bad_locale_!!!"));
  assert.equal(formatForDisplay("1234.5678909", "en"), "1,234.567891");

  // clip must count Unicode code points and stay <= most.
  assert.equal(clip("abcdef", 0), "");
  assert.equal(clip("abcdef", 1), "a");
  assert.equal(clip("abcdef", 4), "abc…");
  assert.equal(Array.from(clip("😀😀😀😀😀", 4)).length, 4);

  // Lone surrogates must be rejected.
  assert.throws(() => currency("U\ud800D"), ReadError);

  // Direct page() call with invalid state must sanitize safely.
  const service = new CurrencyService(async () => new Response("[]", { status: 200 }));
  const renderer = new Renderer({ authorize: () => false });
  try {
    const view = renderer.render(page({
      service,
      state: { mode: "currency", amount: "-5", from: "INVALID", to: "CNY", dimension: "length", converted: true },
      loaded: { kind: "loading" },
      locale: "en",
    })).view;
    assert.equal(JSON.parse(view.state ?? "{}").converted, false);
  } finally { renderer.dispose(); }
});

test("formatForDisplay preserves exact decimals beyond binary float precision across locales and fallback", () => {
  const cmToM = unitConversion("99999999999999999", "cm", "m");
  assert.equal(cmToM.result, "999999999999999.99");
  const displayed = formatForDisplay(cmToM.result, "en");
  assert.equal(displayed, "999,999,999,999,999.99");
  assert.equal(displayed.replace(/,/g, ""), cmToM.result);

  // Boundary decimals with <= 15 integer digits where Number(rounded) rounds or drops digits.
  assert.equal(formatForDisplay("999999999999999.01", "en"), "999,999,999,999,999.01");
  assert.equal(formatForDisplay("-999999999999999.99", "en"), "-999,999,999,999,999.99");
  assert.equal(formatForDisplay("-999999999999999.01", "en"), "-999,999,999,999,999.01");
  assert.equal(formatForDisplay("99999999999999.99", "en"), "99,999,999,999,999.99");
  assert.equal(formatForDisplay("10000000000.000001", "en"), "10,000,000,000.000001");
  assert.equal(formatForDisplay("100000000000.000001", "en"), "100,000,000,000.000001");
  assert.equal(formatForDisplay("123456789012.345679", "en"), "123,456,789,012.345679");
  assert.equal(formatForDisplay("999999999999999", "en"), "999,999,999,999,999");

  // Half-up rounding at the 7th fractional digit still carries accurately at 15+ digits.
  assert.equal(formatForDisplay("999999999999999.9999994", "en"), "999,999,999,999,999.999999");
  assert.equal(formatForDisplay("999999999999999.9999995", "en"), "1000000000000000");

  // >15 integer digits preserve the existing ungrouped rounded string contract unchanged.
  assert.equal(formatForDisplay("99999999999999999", "en"), "99999999999999999");
  assert.equal(formatForDisplay("999999999999999999.999999", "en"), "999999999999999999.999999");
  assert.equal(formatForDisplay("-99999999999999999.5", "de"), "-99999999999999999.5");

  // Non-English locales and invalid-locale fallback preserve exact digits too.
  assert.equal(formatForDisplay("999999999999999.99", "de"), "999.999.999.999.999,99");
  assert.equal(formatForDisplay("999999999999999.99", "zh-Hans"), "999,999,999,999,999.99");
  assert.equal(formatForDisplay("999999999999999.99", "ja"), "999,999,999,999,999.99");
  assert.equal(formatForDisplay("999999999999999.99", "bad_locale_!!!"), "999,999,999,999,999.99");
  assert.equal(formatForDisplay("999999999999999.01", "bad_locale_!!!"), "999,999,999,999,999.01");

  // Ordinary values, small values, and negative zero remain unchanged.
  assert.equal(formatForDisplay("1234.5678909", "en"), "1,234.567891");
  assert.equal(formatForDisplay("-0.0000004", "en"), "0");
  assert.equal(formatForDisplay("-0.0000005", "en"), "-0.000001");

  // Extreme magnitudes (>15 integer digits) preserve the exact rounded string verbatim.
  const huge = `${"9".repeat(320)}.12`;
  assert.equal(formatForDisplay(huge, "en"), huge);
});

test("formatForDisplay matches an independent pure-string decimal oracle across bounded seeded inputs", () => {
  // Independent string-only half-up rounding (6 digits) + grouping oracle (no Number() or BigInt rounding).
  function oracleRound6(raw: string): { neg: boolean; whole: string; frac: string } {
    let neg = raw.startsWith("-");
    const unsigned = neg ? raw.slice(1) : raw;
    const [rawWhole, rawFrac = ""] = unsigned.split(".");
    let whole = rawWhole.replace(/^0+(?=\d)/, "") || "0";
    let frac = rawFrac;
    if (frac.length > 6) {
      const roundUp = frac[6] >= "5";
      frac = frac.slice(0, 6);
      if (roundUp) {
        const digits = (whole + frac).split("").map(ch => ch.charCodeAt(0) - 48);
        let carry = 1;
        for (let i = digits.length - 1; i >= 0 && carry; i--) {
          const sum = digits[i] + carry;
          digits[i] = sum % 10;
          carry = Math.floor(sum / 10);
        }
        if (carry) digits.unshift(1);
        const joined = digits.join("");
        whole = joined.slice(0, joined.length - 6);
        frac = joined.slice(joined.length - 6);
      }
    }
    frac = frac.replace(/0+$/, "");
    if (whole === "0" && frac === "") neg = false;
    return { neg, whole, frac };
  }

  function oracleFormat(raw: string, groupSep: string, decSep: string): string {
    const { neg, whole, frac } = oracleRound6(raw);
    if (whole.length > 15) return (neg ? "-" : "") + whole + (frac ? `.${frac}` : "");
    const grouped = whole.replace(/\B(?=(\d{3})+(?!\d))/g, groupSep);
    return (neg ? "-" : "") + grouped + (frac ? `${decSep}${frac}` : "");
  }

  // Deterministic LCG PRNG (no Math.random or wall clock).
  let state = 0x51f15e;
  const nextInt = (max: number) => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state % max;
  };
  const randDigits = (len: number, nonzeroFirst = false) => {
    let out = "";
    for (let i = 0; i < len; i++) {
      out += String(i === 0 && nonzeroFirst ? 1 + nextInt(9) : nextInt(10));
    }
    return out;
  };

  const samples: string[] = [];
  for (let i = 0; i < 240; i++) {
    const neg = nextInt(3) === 0;
    let whole: string;
    let frac: string;
    const bucket = i % 6;
    if (bucket === 0) {
      // Float64 danger zone: 10..15 integer digits + 2..6 fractional digits (>15 sig digits).
      whole = nextInt(2) === 0 ? "9".repeat(12 + nextInt(4)) : randDigits(11 + nextInt(5), true);
      frac = nextInt(2) === 0 ? `${"0".repeat(nextInt(5))}${1 + nextInt(9)}` : randDigits(2 + nextInt(5));
    } else if (bucket === 1) {
      // Carry-into-integer rounding cases across varying integer lengths.
      whole = nextInt(2) === 0 ? "9".repeat(1 + nextInt(18)) : randDigits(1 + nextInt(18), true);
      frac = `999999${5 + nextInt(5)}`;
    } else if (bucket === 2) {
      // Large integer part (16..36 digits) with optional fractional digits.
      whole = randDigits(16 + nextInt(21), true);
      frac = nextInt(2) === 0 ? "" : randDigits(1 + nextInt(8));
    } else if (bucket === 3) {
      // Sub-unit values near zero, including rounding to 0 and +/-0.000001.
      whole = "0";
      frac = `${"0".repeat(nextInt(7))}${randDigits(1 + nextInt(4))}`;
    } else {
      // General mixed lengths (1..15 whole, 0..9 frac).
      whole = nextInt(5) === 0 ? "0" : randDigits(1 + nextInt(15), true);
      frac = nextInt(4) === 0 ? "" : randDigits(1 + nextInt(9));
    }
    samples.push(`${neg ? "-" : ""}${whole}${frac ? `.${frac}` : ""}`);
  }

  let floatUnsafeSmallWhole = 0;
  let largeWhole = 0;
  let negativeCount = 0;
  let carryIntoWhole = 0;
  let differsFromNumberPath = 0;

  for (const raw of samples) {
    const rounded = oracleRound6(raw);
    const roundedCanonical = `${rounded.neg ? "-" : ""}${rounded.whole}${rounded.frac ? `.${rounded.frac}` : ""}`;
    const expectedEn = oracleFormat(raw, ",", ".");
    const expectedDe = oracleFormat(raw, ".", ",");

    assert.equal(formatForDisplay(raw, "en"), expectedEn, `en mismatch for ${raw}`);
    assert.equal(formatForDisplay(raw, "bad_locale_!!!"), expectedEn, `fallback mismatch for ${raw}`);
    assert.equal(formatForDisplay(raw, "de"), expectedDe, `de mismatch for ${raw}`);

    if (rounded.whole.length <= 15 && rounded.whole.length + rounded.frac.length > 15) {
      floatUnsafeSmallWhole++;
      const broken = new Intl.NumberFormat("en", { maximumFractionDigits: rounded.frac.length }).format(Number(roundedCanonical));
      if (broken !== expectedEn) differsFromNumberPath++;
    }
    if (rounded.whole.length > 15) largeWhole++;
    if (rounded.neg) negativeCount++;
    const rawWhole = (raw.startsWith("-") ? raw.slice(1) : raw).split(".")[0].replace(/^0+(?=\d)/, "") || "0";
    if (rounded.whole !== rawWhole) carryIntoWhole++;
  }

  assert.ok(floatUnsafeSmallWhole >= 30, `expected >= 30 float-unsafe small-whole samples, got ${floatUnsafeSmallWhole}`);
  assert.ok(differsFromNumberPath >= 25, `expected >= 25 samples that break Number(), got ${differsFromNumberPath}`);
  assert.ok(largeWhole >= 30, `expected >= 30 large-whole samples, got ${largeWhole}`);
  assert.ok(negativeCount >= 30, `expected >= 30 negative samples, got ${negativeCount}`);
  assert.ok(carryIntoWhole >= 10, `expected >= 10 carry-into-whole samples, got ${carryIntoWhole}`);
});
