"""Local AI Studio • isolated speech turn & resident fast worker. Adapted from LocalVoiceEngine.
PCM16 mono 16 kHz in. Only JSON lines cross the local stdio boundary.
"""
import base64, functools, gc, hashlib, json, os, re, sys, threading, time
from collections import deque
from pathlib import Path
import numpy as np

def _discover_voice_models():
    env = os.environ.get("LOCALAI_VOICE_MODELS")
    if env:
        return Path(env)
    home = Path.home()
    for candidate in (home / "LocalVoiceEngine/models", home / "Documents/LocalVoiceEngine/models", *home.glob("Documents/*/*/LocalVoiceEngine/models")):
        if candidate.is_dir():
            return candidate
    return home / "Library/Application Support/Local AI Studio/models"


ROOT = _discover_voice_models()
RATE, FRAME = 16000, 512
SILERO_SHA256 = "04cc9b1d08ce38bcaa9d02c488d80d3e6806d17f7eaa7c95982f36a3cbf50b2e"
os.environ.update(HF_HUB_OFFLINE="1", TRANSFORMERS_OFFLINE="1",
                  HF_HUB_DISABLE_TELEMETRY="1", TOKENIZERS_PARALLELISM="false")


def emit(kind, **fields):
    print(json.dumps(dict(type=kind, **fields), ensure_ascii=False), file=sys.__stdout__, flush=True)


_ONES_M = ("", "один", "два", "три", "четыре", "пять", "шесть", "семь", "восемь", "девять",
           "десять", "одиннадцать", "двенадцать", "тринадцать", "четырнадцать", "пятнадцать",
           "шестнадцать", "семнадцать", "восемнадцать", "девятнадцать")
_ONES_F = ("", "одна", "две", *_ONES_M[3:])
_TENS = ("", "", "двадцать", "тридцать", "сорок", "пятьдесят", "шестьдесят", "семьдесят", "восемьдесят", "девяносто")
_HUNDS = ("", "сто", "двести", "триста", "четыреста", "пятьсот", "шестьсот", "семьсот", "восемьсот", "девятьсот")
_LATIN_DIGRAMS = (("tion", "шн"), ("sh", "ш"), ("ch", "ч"), ("th", "т"), ("ph", "ф"), ("qu", "кв"), ("ck", "к"))
_LATIN_CHARS = str.maketrans({
    "a": "а", "b": "б", "c": "к", "d": "д", "e": "е", "f": "ф", "g": "г", "h": "х", "i": "и",
    "j": "дж", "k": "к", "l": "л", "m": "м", "n": "н", "o": "о", "p": "п", "q": "к", "r": "р",
    "s": "с", "t": "т", "u": "у", "v": "в", "w": "в", "x": "кс", "y": "й", "z": "з",
})


def _triad(n, fem=False):
    out = []
    if n >= 100:
        out.append(_HUNDS[n // 100])
        n %= 100
    if n >= 20:
        out.append(_TENS[n // 10])
        n %= 10
    if n:
        out.append((_ONES_F if fem else _ONES_M)[n])
    return out


def _plural(n, one, two, five):
    n %= 100
    if 11 <= n <= 19:
        return five
    d = n % 10
    return one if d == 1 else (two if 2 <= d <= 4 else five)


def _num_ru(s):
    if len(s) > 9 or (len(s) > 1 and s[0] == "0"):
        digits = ("ноль", "один", "два", "три", "четыре", "пять", "шесть", "семь", "восемь", "девять")
        return " ".join(digits[int(c)] for c in s)
    n = int(s)
    if n == 0:
        return "ноль"
    out = []
    if n >= 1_000_000:
        m = n // 1_000_000
        out.extend(_triad(m))
        out.append(_plural(m, "миллион", "миллиона", "миллионов"))
        n %= 1_000_000
    if n >= 1000:
        k = n // 1000
        out.extend(_triad(k, fem=True))
        out.append(_plural(k, "тысяча", "тысячи", "тысяч"))
        n %= 1000
    if n:
        out.extend(_triad(n))
    return " ".join(out)


def ru_normalize(text):
    """Prepare text for Silero RU so numbers, units and Latin words never vanish or raise ValueError."""
    text = text.replace("—", "–").replace("−", "-")
    text = re.sub(r"\bГБ\b|\bГиБ\b", "гигабайт", text)
    text = re.sub(r"\bМБ\b|\bМиБ\b", "мегабайт", text)
    text = re.sub(r"(?<=\d)\s*%", " процентов", text)
    text = re.sub(r"(?<=\d)\s*мс\b", " миллисекунд", text)
    text = re.sub(r"(?<=\d)[.,](?=\d)", " точка ", text)
    text = re.sub(r"\d+", lambda m: " " + _num_ru(m.group(0)) + " ", text)

    def _lat(m):
        w = m.group(0).lower()
        for src, dst in _LATIN_DIGRAMS:
            w = w.replace(src, dst)
        return w.translate(_LATIN_CHARS)

    text = re.sub(r"[A-Za-z]+", _lat, text)
    return re.sub(r"\s+", " ", text).strip()


class Endpoint:
    """Hysteresis, bounded pre-roll and two independent clocks in samples."""
    def __init__(self, mode="auto", threshold=.56, silence=640, maximum=18):
        self.manual = mode in ("ptt", "dictate")
        self.on = min(.85, max(.35, threshold))
        self.off = max(.22, self.on - .19)
        self.tail = max(10, min(55, round(silence/32)))
        self.limit = min(40 if mode == "dictate" else 30, max(3, maximum))*RATE // FRAME
        self.pre = deque(maxlen=10)
        self.frames = []
        self.wait = self.streak = self.last = self.strong = self.voiced = 0
        self.floor = .001
        self.end = ""

    def push(self, x, probability):
        if self.end:
            return
        level = float(np.sqrt(np.mean(x*x)))
        if probability < self.off:
            # Robust against single knocks and clipped peaks.
            self.floor += .08*(min(.35, level)-self.floor)
        enough = level >= max(.0012, min(.055, 1.18*self.floor))
        strong = probability >= self.on and (enough or probability >= .91)
        if not self.frames:
            self.pre.append(x)
            self.wait += 1
            self.streak = self.streak + 1 if strong else 0
            if self.streak >= 3 or self.manual:
                self.frames.extend(self.pre)
                self.last = len(self.frames)
                self.voiced = self.streak
            elif self.wait * FRAME >= RATE * 12:
                self.end = "noise_timeout"
            return
        self.frames.append(x)
        qualifies = strong or (probability >= self.off and enough)
        self.strong = self.strong+1 if qualifies else 0
        if qualifies:
            self.voiced += 1
        # A stray click should never reset the entire hangover.
        if self.strong >= 2:
            self.last = len(self.frames)
        if len(self.frames) >= self.limit:
            self.end = "limit"
        elif not self.manual and len(self.frames)-self.last >= self.tail:
            self.end = "silence"

    def audio(self):
        if not self.frames or (not self.manual and self.voiced < 4):
            return None
        keep = len(self.frames) if self.manual else min(len(self.frames), self.last+5)
        signal = np.concatenate(self.frames[:keep])
        if signal.size < 3200 or np.max(np.abs(signal)) < .003:
            return None
        return signal


class _Cache:
    vad = None
    whisper = None
    whisper_lang = None
    whisper_lock = threading.Lock()
    silero = None


CACHE = _Cache()


def _get_vad():
    import torch
    if CACHE.vad is None:
        from silero_vad import load_silero_vad
        torch.set_num_threads(1)
        CACHE.vad = load_silero_vad()
    else:
        CACHE.vad.reset_states()
    return CACHE.vad, torch


def _get_whisper(language):
    lang = "" if language == "auto" else language
    with CACHE.whisper_lock:
        if CACHE.whisper is not None and CACHE.whisper_lang == lang:
            return CACHE.whisper
        if CACHE.whisper is not None:
            CACHE.whisper = None
            gc.collect()
        from pywhispercpp.model import Model
        weights = ROOT / "ggml-large-v3-turbo-q5_0.bin"
        if not weights.is_file():
            raise FileNotFoundError("Нет локального Whisper large-v3-turbo Q5")
        CACHE.whisper = Model(str(weights), language=lang, print_progress=False,
                              print_realtime=False, print_special=False, n_threads=4)
        CACHE.whisper_lang = lang
        return CACHE.whisper


def _get_silero():
    import torch
    torch.set_num_threads(4)
    if CACHE.silero is None:
        # Only the existing fixed package from LocalVoiceEngine, never a user upload.
        with (ROOT / "silero_tts.pt").open("rb") as f:
            if hashlib.file_digest(f, "sha256").hexdigest() != SILERO_SHA256:
                raise ValueError("Изменился пакет Silero. Выберите VoxCPM2.")
            f.seek(0)
            model = torch.package.PackageImporter(f).load_pickle("tts_models", "model")
            model.to("cpu")
            CACHE.silero = model
    return CACHE.silero, torch


def listen(q):
    turn_id = q.get("id", "")
    end = Endpoint(q["mode"], q["threshold"], q["silence"], q["maximum"])
    emit("ready")
    vad = torch = None
    if not end.manual:
        vad, torch = _get_vad()
    preload_err = []
    preload_thread = None

    def start_preload():
        nonlocal preload_thread
        if preload_thread is not None:
            return

        def runner():
            try:
                _get_whisper(q["language"])
            except Exception as exc:
                preload_err.append(exc)

        preload_thread = threading.Thread(target=runner, daemon=True)
        preload_thread.start()

    if end.manual:
        start_preload()
    residue = b""
    for line in sys.stdin:
        data = json.loads(line)
        if turn_id and data.get("id") and data["id"] != turn_id:
            continue
        if "op" in data:
            continue
        if data.get("finish"):
            end.end = "manual"
            break
        residue += base64.b64decode(data["pcm"], validate=True)
        while len(residue) >= 2*FRAME and not end.end:
            block = np.frombuffer(residue[:2*FRAME], "<i2").astype(np.float32)/32768
            residue = residue[2*FRAME:]
            p = 0.
            if not end.manual:
                with torch.inference_mode():
                    p = float(vad(torch.from_numpy(block), RATE).item())
            was = bool(end.frames)
            end.push(block, p)
            if not was and end.frames:
                emit("speech")
                start_preload()
        if end.end:
            break
    else:
        return
    signal = end.audio()
    emit("endpoint", reason=end.end, samples=0 if signal is None else signal.size)
    if signal is None:
        emit("empty")
        return
    start = time.monotonic()
    if preload_thread is not None:
        preload_thread.join()
    if preload_err:
        raise preload_err[0]
    model = _get_whisper(q["language"])
    if not end.manual:
        torch.set_num_threads(1)
    text = " ".join(s.text.strip() for s in model.transcribe(signal, single_segment=q["mode"] != "dictate", no_context=True) if s.text.strip()).strip()
    if not text:
        emit("empty")
        return
    emit("transcript", text=text, stt_ms=round((time.monotonic()-start)*1000))


def phrases(text):
    # LocalVoiceEngine.TextBuffer, preserving decimal points and bounding each decode.
    text = re.sub(r"[\x60*_#]+", "", text)
    for part in re.split(r"(?<=[.!?…])\s+|\n+", text):
        part = part.strip()
        while len(part) > 110:
            cut = -1
            for m in re.finditer(r"[,;:—–]\s+", part[:160]):
                if m.end() >= 36:
                    cut = m.end()
            if cut > 0:
                yield part[:cut].strip()
                part = part[cut:].strip()
                continue
            if len(part) <= 160:
                break
            pos = part.rfind(" ", 40, 160)
            if pos < 0:
                pos = 160
            yield part[:pos]
            part = part[pos:].strip()
        if part:
            yield part


def chunks(q):
    if q.get("fast"):
        model, torch = _get_silero()
        for part in phrases(q["text"]):
            clean = ru_normalize(part)
            if not re.search(r"[а-яё]", clean.lower()):
                continue
            with torch.inference_mode():
                yield model.apply_tts(text=clean, speaker="eugene", sample_rate=24000).cpu().numpy(), 24000
        return
    import mlx.core as mx
    from mlx_audio.tts.utils import load_model
    mx.set_cache_limit(64*1024**2)
    if not (Path(q["model"])/"config.json").is_file():
        raise FileNotFoundError("Нет локальной модели VoxCPM2")
    model = load_model(q["model"], lazy=True)
    # Quantize only the two language transformers on a constrained Mac.
    # Never write into model files or change the VAE.
    bits=int(q.get("quant_bits",6 if q.get("compact") else 0))
    if bits in (4,6,8):
        import mlx.nn as nn
        for net in (model.base_lm, model.residual_lm):
            nn.quantize(net, group_size=64, bits=bits,
                        class_predicate=lambda path, m: isinstance(m, nn.Linear)
                        and m.weight.shape[-1] % 64 == 0)
            mx.eval(net.parameters())
        mx.clear_cache()
    if hasattr(model, "_encode_wav"):
        model._encode_wav = functools.lru_cache(maxsize=4)(model._encode_wav)
    ref = q.get("path")
    options = dict(ref_audio=ref) if ref else dict(instruct="Warm, clear conversational voice")
    if ref and q.get("reference"):
        options.update(prompt_audio=ref, prompt_text=q["reference"].rstrip() + " ")
    for part in phrases(q["text"]):
        for result in model.generate(text=part, max_tokens=min(480, 40+len(part)*3), **options):
            yield np.asarray(result.audio, dtype=np.float32).reshape(-1), int(result.sample_rate)


def speak(q):
    start = time.monotonic()
    seq = 0
    for samples, rate in chunks(q):
        if not samples.size or not np.isfinite(samples).all():
            raise ValueError("Некорректный звук от синтезатора")
        if np.max(np.abs(samples)) < .0001:
            raise ValueError("Синтезатор вернул тишину")
        pcm = (np.clip(samples, -1, 1)*32767).astype("<i2")
        for offset in range(0, len(pcm), rate//5):
            block = pcm[offset:offset+rate//5]
            emit("audio", pcm=base64.b64encode(block).decode(), rate=rate, seq=seq,
                 ms=round((time.monotonic()-start)*1000))
            seq += 1
    if not seq:
        raise ValueError("Нет текста для озвучивания")
    mx = sys.modules.get("mlx.core")
    emit("complete", packets=seq, mlx_peak_mib=round(mx.get_peak_memory()/2**20) if mx else 0)


def run_job(job):
    (listen if job["op"] == "listen" else speak)(job)


if __name__ == "__main__":
    sys.stdout = sys.stderr
    resident = "--resident" in sys.argv[1:]
    if resident:
        while True:
            raw = sys.stdin.readline()
            if not raw:
                break
            try:
                job = json.loads(raw)
            except Exception:
                continue
            if "op" not in job:
                continue
            try:
                run_job(job)
            except Exception as e:
                emit("error", error=f"{type(e).__name__} · {str(e)[:190]}")
                sys.exit(1)
    else:
        try:
            job = json.loads(sys.stdin.readline())
            run_job(job)
        except Exception as e:
            emit("error", error=f"{type(e).__name__} · {str(e)[:190]}")
            sys.exit(1)

