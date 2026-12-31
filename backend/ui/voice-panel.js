window.voiceMarkup=`<section class="vpage">
<div class="vtitle"><div><div class="eyebrow">Локальный диалог</div><h1>Разговор</h1></div><button class="subtle" id="backChat">Вернуться в чат ↗</button></div>
<div class="vbox" id="voiceBox">
<div class="vwave"></div><div class="vcore"><svg width="29" height="29" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round"><rect x="9" y="2" width="6" height="13" rx="3"/><path d="M5 10v2a7 7 0 0 0 14 0v-2M12 19v3"/></svg></div>
<strong id="voiceStatus" role="status">Готов к разговору</strong>
<meter min="0" max="1" value="0" id="voiceMeter" aria-label="Уровень микрофона"></meter>
<div class="vactions"><button id="grantQuick" class="primary" hidden>Разрешить микрофон</button><button id="voiceStart" class="primary">Начать разговор</button><button id="voicePTT">Удерживать для речи</button><button id="voiceFinish" class="primary" hidden>Завершить фразу</button><button id="voiceInterrupt" hidden>Перебить</button><button id="voiceStop" hidden>■ Стоп</button></div>
</div>
<div id="voiceLog"></div>
<fieldset id="voicePanel">

<div class="vgrid">
<label>Модель чата<select id="voiceModel"></select></label>
<label>Голос ответа<select id="voicePick" data-pref="Voice"></select></label>
</div><details id="voiceAdvanced" class="disclosure" data-disclosure="voice-advanced"><summary>Настройки разговора</summary><div class="vrow"><label><input id="voiceLoop" type="checkbox" checked> Продолжать после ответа</label><button id="grant">Разрешить микрофон</button></div><div class="vgrid"><label>Вход<select id="voiceDevice" data-pref="Device"></select></label><label>Распознавание<select data-pref="Language"><option value="ru">Русский</option><option value="en">English</option><option value="auto">Авто</option></select></label><label>Инструкция для разговора<select data-pref="VoicePrompt"></select></label>
<label>Инструкция для чатов<select data-pref="ChatPrompt"></select></label>
</div>
<div class="vactions"><button id="showVoices">＋ Голоса из WAV</button><button id="showPrompts">Редактор инструкций</button></div>
<div id="presetEditor" hidden>
<div class="vrow"><strong id="editorName"></strong><button id="closeEditor">Закрыть</button></div>
<div class="vgrid"><label>Пресет<select id="presetPick"></select></label><label>Название<input id="presetName" maxlength="70"></label></div>
<div id="wavFields"><input id="wavFile" type="file" accept=".wav,audio/wav" aria-label="PCM16 WAV"><div class="vactions"><button type="button" id="recordPreset">● Записать с микрофона</button><button type="button" id="finishPreset" hidden>■ Завершить запись</button><button type="button" id="previewRecorded" hidden>▶ Прослушать запись</button></div><p id="presetRecordStatus">PCM16 WAV · любая длительность. Запишите голос или выберите файл.</p><label><input type="checkbox" id="agree"> У меня есть разрешение на использование этого голоса</label></div>
<textarea id="presetText" aria-label="Текст пресета" rows="4" maxlength="1800"></textarea>
<div class="vactions"><button class="primary" id="savePreset">Сохранить</button><button id="preview">▶ Образец</button><button id="removePreset">Удалить</button></div>
</div>
<details><summary>Чувствительность и паузы</summary>
<label>Порог речи<input type="range" min=".35" max=".85" step=".01" data-pref="Threshold"><output></output></label>
<label>Тишина<input type="range" min="320" max="1760" step="40" data-pref="Silence"><output></output></label>
<label>Предел фразы<input type="range" min="3" max="30" step="1" data-pref="Maximum"><output></output></label>
<p>Выше порог — меньше ложных срабатываний. Без речи ожидание закончится через 12 секунд. В шумной комнате удерживайте кнопку до конца фразы.</p></details>
<p>История общая с текущим чатом. Во время ответа микрофон выключен. Запись обрабатывается на Mac и не сохраняется.</p>
</details></fieldset></section>`
