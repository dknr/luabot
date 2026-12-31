-- gork.lua: mention-driven chat against an OpenAI-compatible
-- /chat/completions endpoint, with per-room conversation history.
--
-- Config lives under "luabot": { "gork": ... } in config.json:
--   llm:  base_url, api_key, model, max_history, history_timeout,
--         reasoning_effort (omit/"" to skip), max_tokens (0 to skip),
--         max_image_dimension (images are resized to fit this box before
--         entering history; defaults to 1024)
--   gork: system_prompt, mention (defaults to bot.user_id), markdown
--         (defaults to true), trigger_words (array, matched case-insensitively
--         at word boundaries in the message body; empty by default)
--
-- LLM calls run on bot.defer, so a slow model never stalls the sync loop.

local function cfg_get(t, key, default)
  if type(t) == "table" and t[key] ~= nil then return t[key] end
  return default
end

local llm_cfg = cfg_get(config, "llm", {})
local gork_cfg = cfg_get(config, "gork", {})

local BASE_URL = cfg_get(llm_cfg, "base_url", "http://localhost:8080")
local API_KEY = cfg_get(llm_cfg, "api_key", "")
local MODEL = cfg_get(llm_cfg, "model", "llama-3.2-3b-instruct")
local MAX_HISTORY = cfg_get(llm_cfg, "max_history", 100)
local HISTORY_TIMEOUT = cfg_get(llm_cfg, "history_timeout", "15m")
local REASONING_EFFORT = cfg_get(llm_cfg, "reasoning_effort", "low")
local MAX_TOKENS = cfg_get(llm_cfg, "max_tokens", 2048)
local MAX_IMAGE_DIMENSION = cfg_get(llm_cfg, "max_image_dimension", 1024)
local SYSTEM_PROMPT = cfg_get(gork_cfg, "system_prompt",
  "You are gork, a witty troglodyte. Prefer brief, poignant responses.")
local MENTION = cfg_get(gork_cfg, "mention", bot.user_id)
local MARKDOWN = cfg_get(gork_cfg, "markdown", true)
local TRIGGER_WORDS = cfg_get(gork_cfg, "trigger_words", {})
if type(TRIGGER_WORDS) ~= "table" then TRIGGER_WORDS = {} end

-- parse_duration turns "15m", "90s", "24h" (or a bare number of seconds)
-- into seconds. Returns nil on anything unparseable.
-- ltrim strips leading whitespace (string.match is unavailable).
local function ltrim(s)
  local i = 1
  while i <= #s do
    local c = s:sub(i, i)
    if c == " " or c == "\t" or c == "\n" or c == "\r" then
      i = i + 1
    else
      break
    end
  end
  return s:sub(i)
end

local function parse_duration(s)
  if type(s) == "number" then return s end
  if type(s) ~= "string" then return nil end
  local unit, numpart = "", s
  local last = s:sub(-1)
  if last == "m" or last == "h" or last == "d" or last == "s" then
    unit, numpart = last, s:sub(1, -2)
  end
  local n = tonumber(numpart)
  if not n then return nil end
  if unit == "m" then return n * 60
  elseif unit == "h" then return n * 3600
  elseif unit == "d" then return n * 86400
  else return n end
end

local TIMEOUT_MS = (parse_duration(HISTORY_TIMEOUT) or 900) * 1000

----------------------------------------------------------------------
-- Mention detection (port of gorkbot's word-boundary matching).
----------------------------------------------------------------------

local function is_word_char(c)
  return c == "_" or (c >= "0" and c <= "9") or (c >= "a" and c <= "z")
    or (c >= "A" and c <= "Z")
end

local function at_boundary(content, pos, needle)
  local after = pos + #needle
  return after > #content or not is_word_char(content:sub(after, after))
end

-- Returns the start index of needle at a word boundary, or nil.
local function find_at_boundary(content, needle)
  local offset = 1
  while true do
    local s = content:find(needle, offset, true)
    if not s then return nil end
    if at_boundary(content, s, needle) then return s end
    offset = s + 1
  end
end

local function short_form(mention)
  local i = mention:find(":", 1, true)
  if i and i > 1 then return mention:sub(1, i - 1) end
  return nil
end

-- True when any configured trigger word appears in body at a word boundary
-- (case-insensitive). "cave" matches "Cave" and "in the cave?" but not
-- "caveman".
local function has_trigger_word(body)
  if body == "" or #TRIGGER_WORDS == 0 then return false end
  local lower = body:lower()
  for _, word in ipairs(TRIGGER_WORDS) do
    if type(word) == "string" and word ~= "" then
      if find_at_boundary(lower, word:lower()) then return true end
    end
  end
  return false
end

local function has_mention(content, mention)
  if mention == "" or content == "" then return false end
  if find_at_boundary(content, mention) then return true end
  local short = short_form(mention)
  return short ~= nil and find_at_boundary(content, short) ~= nil
end

-- Text after the mention, or "" if the mention is absent at a boundary.
local function extract_prompt(content, mention)
  if mention == "" then return content end
  local s = find_at_boundary(content, mention)
  if s then return ltrim(content:sub(s + #mention)) end
  local short = short_form(mention)
  if short and not find_at_boundary(content, mention) then
    local s2 = find_at_boundary(content, short)
    if s2 then return ltrim(content:sub(s2 + #short)) end
  end
  return ""
end

local function has_html_mention(html_body, mention)
  if html_body == "" or mention == "" then return false end
  return html_body:find("matrix.to/#/" .. mention, 1, true) ~= nil
end

-- Text after the mention anchor in an HTML body, tags stripped.
local function extract_html_prompt(html_body, mention)
  if html_body == "" or mention == "" then return "" end
  local href = html_body:find("matrix.to/#/" .. mention, 1, true)
  if not href then return "" end
  local close = html_body:find("</a>", href, true)
  if not close then return "" end
  local text = html_body:sub(close + 4)
  local out = {}
  local i = 1
  while i <= #text do
    local lt = text:find("<", i, true)
    if not lt then
      out[#out + 1] = text:sub(i)
      break
    end
    if lt > i then out[#out + 1] = text:sub(i, lt - 1) end
    local gt = text:find(">", lt, true)
    if not gt then break end
    i = gt + 1
  end
  local text = ltrim(table.concat(out))
  if text:sub(1, 1) == ":" then text = ltrim(text:sub(2)) end
  return text
end

----------------------------------------------------------------------
-- Per-room history. Timed by event timestamps (ms), never a wall clock,
-- so a script reload simply starts fresh.
----------------------------------------------------------------------

local histories = {}

local function get_history(room_id, now_ms)
  local h = histories[room_id]
  if not h then
    h = { messages = {}, last = now_ms }
    histories[room_id] = h
  end
  if now_ms - h.last > TIMEOUT_MS then
    h.messages = {}
  end
  h.last = now_ms
  return h
end

local function add_history(room_id, role, content, now_ms)
  local h = get_history(room_id, now_ms)
  h.messages[#h.messages + 1] = { role = role, content = content }
  while #h.messages > MAX_HISTORY do
    table.remove(h.messages, 1)
  end
end

-- Multimodal history entries carry content parts instead of a plain string;
-- call_llm passes history through verbatim, so the request shape follows.
local function is_image_entry(m)
  return type(m.content) == "table"
end

-- At most this many image entries are kept per room. Older ones are demoted
-- to their text part, so a chat full of pictures cannot balloon history
-- into hundreds of MiB of base64.
local MAX_IMAGE_ENTRIES = 3

local function add_image_history(room_id, sender, caption, data, ctype, now_ms)
  local text = sender .. ": " .. (caption ~= "" and caption or "[📷 image]")
  local h = get_history(room_id, now_ms)
  h.messages[#h.messages + 1] = {
    role = "user",
    content = {
      { type = "image_url", image_url = { url = "data:" .. ctype .. ";base64," .. base64.encode(data) } },
      { type = "text", text = text },
    },
  }
  local images = 0
  for _, m in ipairs(h.messages) do
    if is_image_entry(m) then images = images + 1 end
  end
  for _, m in ipairs(h.messages) do
    if images <= MAX_IMAGE_ENTRIES then break end
    if is_image_entry(m) then
      m.content = m.content[2].text -- demote to the text part
      images = images - 1
    end
  end
  while #h.messages > MAX_HISTORY do
    table.remove(h.messages, 1)
  end
end

local function add_image_placeholder(room_id, sender, caption, now_ms)
  add_history(room_id, "user",
    sender .. ": [📷 image]" .. (caption ~= "" and " " .. caption or ""), now_ms)
end

----------------------------------------------------------------------
-- LLM call.
----------------------------------------------------------------------

local function call_llm(history)
  local messages = {}
  if SYSTEM_PROMPT ~= "" then
    messages[#messages + 1] = { role = "system", content = SYSTEM_PROMPT }
  end
  for _, m in ipairs(history) do
    messages[#messages + 1] = m
  end
  local req = { model = MODEL, messages = messages }
  if REASONING_EFFORT ~= "" then req.reasoning_effort = REASONING_EFFORT end
  if MAX_TOKENS and MAX_TOKENS > 0 then req.max_tokens = MAX_TOKENS end

  local headers = { ["Content-Type"] = "application/json" }
  if API_KEY ~= "" then headers["Authorization"] = "Bearer " .. API_KEY end

  local resp, err = http.post(BASE_URL .. "/chat/completions",
    json.encode(req),
    { timeout = 120, headers = headers })
  if not resp then return nil, err end
  if resp.status ~= 200 then
    return nil, "LLM status " .. tostring(resp.status) .. ": " .. resp.body:sub(1, 512)
  end
  local decoded, derr = json.decode(resp.body)
  if not decoded then return nil, "LLM decode error: " .. tostring(derr) end
  local choice = decoded.choices and decoded.choices[1]
  local content = choice and choice.message and choice.message.content
  if type(content) ~= "string" or content == "" then
    return nil, "LLM returned no content"
  end
  return ltrim(content), nil
end

-- IDs of messages gork has sent, per room. A reply (or thread) targeting
-- one of these triggers gork just like a mention. In-memory only, like
-- history: replies to messages sent before a restart do not trigger.
local SENT_CAP = 500
local sent_ids = {}

local function record_sent(room_id, id)
  if not id or id == "" then return end
  local bucket = sent_ids[room_id]
  if not bucket then
    bucket = { list = {}, set = {} }
    sent_ids[room_id] = bucket
  end
  if not bucket.set[id] then
    bucket.list[#bucket.list + 1] = id
    bucket.set[id] = true
    if #bucket.list > SENT_CAP then
      bucket.set[bucket.list[1]] = nil
      table.remove(bucket.list, 1)
    end
  end
end

local function is_reply_to_gork(evt)
  if evt.reply_to == "" then return false end
  local bucket = sent_ids[evt.room_id]
  return bucket ~= nil and bucket.set[evt.reply_to] == true
end

local function answer(room_id, now_ms)
  bot.typing(room_id, true, 30)
  local content, err = call_llm(get_history(room_id, now_ms).messages)
  bot.typing(room_id, false)
  if not content then
    log.error("gork: LLM call failed:", err)
    record_sent(room_id, bot.send(room_id, "gork fail. try again later."))
    return
  end
  add_history(room_id, "assistant", content, now_ms)
  local opts = { body = content }
  if MARKDOWN then
    local html = markdown.render(content)
    if html ~= "" then
      opts.formatted_body = html
      opts.format = "html"
    end
  end
  record_sent(room_id, bot.send(room_id, opts))
end

-- Download an image event's media and fold it into room history as a
-- multimodal user turn, so the next answer (and every later one, until the
-- history timeout or eviction) has it in context. A triggered caption
-- (mention, trigger word, reply) answers immediately, in the same job, so
-- the image is always in history before the request is built.
local function handle_image(evt)
  local data, ctype = bot.download(evt, { max_bytes = 5 * 1024 * 1024 })
  if data then
    -- Vision encoders tile large images, so a 2544x1918 original costs
    -- thousands of prompt tokens for detail the model downsamples away.
    -- Resize before the bytes enter history (once, not per answer).
    local resized, rtype = image.resize(data, MAX_IMAGE_DIMENSION, MAX_IMAGE_DIMENSION)
    if resized then data, ctype = resized, rtype end
    add_image_history(evt.room_id, evt.sender, evt.body, data, ctype, evt.timestamp)
  else
    log.warn("gork: image download failed:", ctype)
    add_image_placeholder(evt.room_id, evt.sender, evt.body, evt.timestamp)
  end
  if has_html_mention(evt.formatted_body, MENTION)
    or has_mention(evt.body, MENTION)
    or is_reply_to_gork(evt)
    or has_trigger_word(evt.body) then
    answer(evt.room_id, evt.timestamp)
  end
end

on_message(function(evt)
  if evt.sender == bot.user_id then return end
  if evt.msgtype == "m.image" or evt.msgtype == "m.file" then
    bot.defer(function() handle_image(evt) end, evt)
    return
  end
  if evt.body == "" and evt.formatted_body == "" then return end

  add_history(evt.room_id, "user", evt.sender .. ": " .. evt.body, evt.timestamp)

  local mentioned = has_html_mention(evt.formatted_body, MENTION)
    or has_mention(evt.body, MENTION)
    or is_reply_to_gork(evt)
    or has_trigger_word(evt.body)
  if not mentioned then return end

  local room_id, now_ms = evt.room_id, evt.timestamp
  bot.defer(function() answer(room_id, now_ms) end, evt)
end)
