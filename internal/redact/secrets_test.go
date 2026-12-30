package redact

import (
	"bytes"
	"encoding/base64"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
)

// In these tests, every secret has HIDE in it and everything that has to stay has KEEP.
// Shapes of real keys are put together at run time, so that secret scanners don't flag
// this file.
const hide = "HIDEa1b2c3d4e5f6a7b8c9d0e1f2a3b4"

func check(t *testing.T, what, in, got string) {
	t.Helper()
	if strings.Contains(got, "HIDE") {
		t.Errorf("%s: a secret is readable:\n in  %q\n got %q", what, in, got)
	}
	if want := strings.Count(in, "KEEP"); strings.Count(got, "KEEP") != want {
		t.Errorf("%s: something useful was masked:\n in  %q\n got %q", what, in, got)
	}
	if strings.Contains(in, "HIDE") && !strings.Contains(got, "REDACTED") {
		t.Errorf("%s: no mask in %q", what, got)
	}
}

func TestNames(t *testing.T) {
	r := New()
	for _, name := range []string{
		"X-Auth-Key", "Ocp-Apim-Subscription-Key", "X-Functions-Key", "X-Auth", "X-Master-Key", "X-Encryption-Key",
		"X-Shopify-Hmac-Sha256", "X-Shopify-Access-Token", "Stripe-Signature", "X-Twilio-Signature", "Paypal-Transmission-Sig",
		"DD-APPLICATION-KEY", "X-Amz-Security-Token", "X-Amz-Server-Side-Encryption-Customer-Key",
		"tokens", "secrets", "api_keys", "apiKeys", "passwords", "cookies", "access_tokens", "pass", "smtpPass", "DB_PASS", "user[pass]",
		"pw", "bearer", "creds", "passcode", "encryption_key", "signingKey", "card[cvc]", "payment_method_data[card][cvc]", "payment_method_data[card][number]",
		"card.number", "sig", "hmac", "auth", "_auth", "otp", "ssn", "jwt", "code_verifier", "SAMLResponse", "token_hash", "appsecret_proof", "SECRET_KEY_BASE", "JWT_PRIVATE_KEY_BASE64", "aeg-sas-key",
		"password_confirmation", "password2", "db_password_old", "secretValue", "SecretString",
		"transactionKey", "security_code", "securityCode", "card[security_code]",
		"SENDGRID_KEY", "APP_KEY", "STRIPE_KEY_2", "SUPABASE_SERVICE_ROLE_KEY",
	} {
		if !r.Sensitive(name) {
			t.Errorf("%s isn't masked", name)
		}
	}
	for _, name := range []string{
		"max_tokens", "total_tokens", "input_tokens", "X-Ratelimit-Remaining-Tokens", "token_type", "tokenizer", "Idempotency-Key", "idempotency_key", "IDEMPOTENCY_KEY",
		"nextPageToken", "next_token", "NextContinuationToken", "key", "KEY", "Key", "sort_key", "SORT_KEY", "partition_key", "primary_key", "cache_key", "object_key",
		"public_key", "publicKey", "STRIPE_PUBLISHABLE_KEY", "publishable_key", "NEXT_PUBLIC_STRIPE_KEY", "VAPID_PUBLIC_KEY", "SSL_KEY",
		"author", "authorId", "authentication_method", "passed", "bypass", "BYPASS", "compass", "passenger", "monkey", "MONKEY", "keyboard", "keyword", "hotkey", "turkey",
		"database", "codebase", "threshold", "renew", "signal", "design", "sigma", "secretary", "cookie_policy", "password_required", "has_password_reset", "X-Access-Key-Id", "AWSAccessKeyId", "code", "number", "order_number",
		"transaction_id", "security_code_check", "pan", "japan", "ccNumber", "accNumber",
		"session_id", "pin", "value", "name", "", "[]", "-",
	} {
		if r.Sensitive(name) {
			t.Errorf("%s is masked", name)
		}
	}
}

// What real services put in addresses.
func TestAddresses(t *testing.T) {
	r := New()
	for _, in := range []string{
		"https://hooks.slack.com/services/T0KEEP000/B00000000/" + hide,
		"https://hooks.slack.com/workflows/T0KEEP000/A00000000/123456/" + hide,
		"https://discord.com/api/webhooks/112233445566/" + hide + "?wait=KEEP",
		"https://discord.com/api/v10/webhooks/112233445566/" + hide + "/messages/KEEP",
		"https://hooks.slack.com/commands/T0KEEP000/123456/" + hide,
		"https://discord.com/api/v10/interactions/112233445566/" + hide + "/callback?KEEP",
		"https://api.telegram.org/bot123456789:" + hide + "/sendMessage?chat=KEEP",
		"https://api.telegram.org/file/bot123456789%3A" + hide + "/photos/KEEP.jpg",
		"https://acme.webhook.office.com/webhookb2/KEEP@guid/IncomingWebhook/" + hide + "/guid",
		"https://hooks.zapier.com/hooks/catch/1234/" + hide + "/",
		"https://maker.ifttt.com/trigger/KEEP/with/key/" + hide,
		"http://127.0.0.1:9000/hooks/sk" + "_live_" + hide + "/KEEP",
		"https://acct.blob.core.windows.net/KEEP/a.txt?sv=2024-11-04&se=2027-01-01T00%3A00%3A00Z&sr=b&sp=r&sig=" + hide + "%3D",
		"https://bucket.s3.amazonaws.com/KEEP?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=" + hide + "%2F20260101%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20260101T000000Z&X-Amz-Expires=900&X-Amz-Security-Token=" + hide + "&X-Amz-Signature=" + hide + "&X-Amz-SignedHeaders=host",
		"https://bucket.s3.amazonaws.com/KEEP?AWSAccessKeyId=" + "ASIA" + strings.Repeat("Q", 16) + "&Signature=" + hide + "%3D&Expires=1700000000",
		"https://storage.googleapis.com/KEEP?X-Goog-Credential=" + hide + "&X-Goog-Signature=" + hide,
		"https://d111.cloudfront.net/KEEP?Expires=1&Signature=" + hide + "~_&Key-Pair-Id=KEEP",
		"https://fn.azurewebsites.net/api/KEEP?code=" + hide + "%3D%3D&name=KEEP",
		"http://127.0.0.1/oauth/callback?state=KEEP&code=4/0" + hide,
		"https://chat.googleapis.com/v1/spaces/KEEP/messages?key=" + "AIza" + strings.Repeat("b", 35) + "&token=" + hide,
		"https://maps.googleapis.com/maps/api/geocode/json?address=KEEP&key=" + "AIza" + strings.Repeat("b", 35),
		"https://shop.test/auth/callback?hmac=" + hide + "&shop=KEEP",
		"https://proj.supabase.co/auth/v1/verify?token=" + hide + "&type=signup&redirect_to=https://KEEP",
		"https://api.test/v1?password=it's,HIDE;and#HIDE&page=KEEP",
		"https://api.test/v1?card%5Bcvc%5D=HIDE&card[number]=HIDE&next=KEEP",
		"https://api.test/login?next=https%3A%2F%2Fapp.test%2Fcb%3Ftoken%3D" + hide + "%26page%3DKEEP",
		"https://api.test/login?next=https://app.test/cb?token=" + hide,
		"https://app.test/cb#access_token=" + hide,
		"/v1/KEEP?api_key=" + hide,
		"postgres://KEEP:HIDE/with/slash@127.0.0.1/db",
		"postgres://KEEP:HIDE@with@at@KEEP:5432/db",
		"redis://:HIDE@KEEP:6379",
		"https://api.weather.test/KEEP?q=KEEP&appid=" + hide, "https://maps.test/KEEP?key=" + hide,
		"https://files.test/get?key=KEEP/2026/01/a-long-name-1.png", "https://cache.test/get?key=KEEP0000-e29b-41d4-a716-446655440000",
		// Nothing to hide
		"http://127.0.0.1:8080/users/@KEEP", "https://registry.test:443/@KEEP/pkg", "http://h:80?mail=KEEP@example.com",
		"https://api.test/items?key=KEEP&sort_key=KEEP&page_token=KEEP&code=KEEP&author=KEEP&max_tokens=10KEEP&tokens=5000",
		"https://api.test/webhooks/12/KEEP", "https://api.test/v1/services/KEEP/T/x",
	} {
		got, n := r.URL(in)
		check(t, "URL", in, got)
		if again, m := r.URL(got); again != got || m != 0 {
			t.Errorf("a second pass changed %q to %q (%d)", got, again, m)
		}
		if text, _ := r.Text(in); n > 0 {
			check(t, "Text", in, text)
		}
	}
	for _, in := range []string{"/send?number=5511999998888", "/orders?number=20261230123456", "/x?number=550e8400-e29b-41d4"} {
		if got, n := r.URL(in); n != 0 {
			t.Errorf("%s became %s", in, got)
		}
	}
	// A client may escape the mask that it got from a recorded answer.
	if got, _ := r.URL("/files/%5BREDACTED%5D?x=%5BREDACTED%5D"); got != "/files/"+Mask+"?x="+Mask {
		t.Errorf("the escaped mask became %q", got)
	}
	if got, _ := r.URL("/v1/items?a=1&b=x%20y&&c&d=%zz"); got != "/v1/items?a=1&b=x%20y&&c&d=%zz" {
		t.Errorf("an address with no secret became %q", got)
	}
}

// What real services put in bodies.
func TestBodies(t *testing.T) {
	const jsonType, formType, xmlType = "application/json", "application/x-www-form-urlencoded", "text/xml"
	r := New()
	for name, tt := range map[string]struct{ kind, in string }{
		"OpenAI":         {jsonType, `{"model":"KEEP","max_tokens":512,"messages":[{"role":"user","content":"KEEP: what is a token = a word?"}],"usage":{"total_tokens":5},"logit_bias":{"50256":-100}}`},
		"Anthropic":      {jsonType, `{"id":"msg_KEEP","usage":{"input_tokens":10,"output_tokens":5},"stop_reason":"KEEP"}`},
		"Cohere":         {jsonType, `{"meta":{"tokens":{"input_tokens":5,"output_tokens":7},"note":"KEEP"}}`},
		"Stripe card":    {formType, "type=KEEP&card[number]=HIDE&card[cvc]=HIDE&card%5Bexp_year%5D=KEEP&payment_method_data[card][number]=HIDE"},
		"Stripe source":  {formType, "source[object]=card&source[number]=4242424242424242&source[cvc]=HIDE&amount=KEEP"},
		"Stripe answer":  {jsonType, `{"id":"pi_KEEP","client_secret":"pi_3_secret_HIDE","payment_method_types":["KEEP"],"cvc_check":"KEEP"}`},
		"card in JSON":   {jsonType, `{"card":{"number":"HIDE","cvc":"HIDE","exp":"KEEP"},"order":{"number":"KEEP"}}`},
		"PayPal card":    {jsonType, `{"payment_source":{"card":{"number":"4242424242424242","expiry":"KEEP","security_code":"HIDE"}}}`},
		"card numbers":   {jsonType, `{"pan":"4242424242424242","ccNumber":"4242424242424242","x":{"pan":4242424242424242},"cc":"KEEP@example.com","y":{"pan":"KEEP","ccNumber":"KEEP"}}`},
		"card in a form": {formType, "pan=4242424242424242&cc_number=4242424242424242&note=KEEP"},
		"card in XML":    {xmlType, `<Card><Type>KEEP</Type><Number>4242424242424242</Number><SecurityCode>HIDE</SecurityCode></Card><p:Number> 4242424242424242 </p:Number><Order><Number>KEEP</Number></Order>`},
		"Authorize.net":  {jsonType, `{"createTransactionRequest":{"merchantAuthentication":{"name":"KEEP","transactionKey":"HIDE"},"refId":"KEEP"}}`},
		"the same, XML":  {xmlType, `<merchantAuthentication><name>KEEP</name><transactionKey>HIDE</transactionKey></merchantAuthentication>`},
		"Paystack":       {jsonType, `{"id":"KEEP","authorization":{"authorization_code":"AUTH_HIDE","log":[{"by":{"code":"HIDE"}}],"reusable":true},"card":{"type":"KEEP"}}`},
		"Twilio":         {formType, "To=%2BKEEP&From=%2BKEEP&Body=KEEP&StatusCallback=https%3A%2F%2FKEEP%3Ftoken%3DHIDEabc"},
		"SendGrid":       {jsonType, `{"personalizations":[{"to":[{"email":"KEEP"}]}],"content":[{"value":"KEEP"}],"note":"` + "SG." + hide + "." + hide + `"}`},
		"Shopify":        {jsonType, `{"client_id":"KEEP","client_secret":"HIDE","code":"` + hide + `","shop":{"myshopify_domain":"KEEP"},"seen":"` + "shpat" + "_" + strings.Repeat("0a", 16) + `"}`},
		"Supabase login": {jsonType, `{"access_token":"HIDE","token_type":"KEEP","refresh_token":"HIDE","user":{"email":"KEEP"}}`},
		"Supabase check": {jsonType, `{"type":"KEEP","token_hash":"HIDE"}`},
		"OAuth code":     {formType, "grant_type=KEEP&code=" + hide + "&redirect_uri=KEEP&client_id=KEEP&client_secret=HIDE&code_verifier=HIDE"},
		"OAuth password": {formType, "grant_type=password&username=KEEP&password=HIDE&scope=KEEP"},
		"OAuth JWT":      {formType, "grant_type=KEEP&assertion=" + strings.ReplaceAll(jwt, "aaaa", "HIDE")},
		"GitHub answer":  {formType, "access_token=HIDE&scope=KEEP&token_type=KEEP"},
		"AWS STS": {xmlType, `<AssumeRoleResponse><Credentials><AccessKeyId>` + awsKey + `</AccessKeyId><SecretAccessKey>HIDE/a+b</SecretAccessKey>
			<SessionToken>
				HIDE//HIDE==
			</SessionToken><Expiration>KEEP</Expiration></Credentials></AssumeRoleResponse>`},
		"AWS list":            {xmlType, `<ListBucketResult><Key>KEEP</Key><NextContinuationToken>KEEP</NextContinuationToken></ListBucketResult>`},
		"AWS secret":          {jsonType, `{"Name":"KEEP","SecretString":"{\"user\":\"u\",\"any\":\"HIDE\"}"}`},
		"AWS parameter":       {jsonType, `{"Parameter":{"Name":"/KEEP/db/password","Type":"SecureString","Value":"HIDE"}}`},
		"AWS login":           {jsonType, `{"AuthFlow":"KEEP","AuthParameters":{"USERNAME":"KEEP","PASSWORD":"HIDE","SECRET_HASH":"HIDE"}}`},
		"Google Batch":        {"multipart/mixed; boundary=b", "--b\r\nContent-Type: application/http\r\n\r\nGET /KEEP HTTP/1.1\r\nX-Api-Key: HIDE\r\nAuthorization: Basic HIDE\r\nAccept: KEEP\r\n\r\n--b--\r\n"},
		"SOAP":                {xmlType, `<s:Envelope><wsse:Username>KEEP</wsse:Username><wsse:Password Type="KEEP">HIDE</wsse:Password><Pass><![CDATA[HIDE<b>HIDE]]></Pass><Author>KEEP</Author></s:Envelope>`},
		"XML attributes":      {xmlType, `<config><user name="KEEP" password="HIDE"/><add key="ApiKey" value="HIDE"/><add key="Color" value="KEEP"/></config>`},
		"SAML":                {formType, "SAMLResponse=HIDE%3D%3D&RelayState=KEEP"},
		"lists and maps":      {jsonType, `{"tokens":["HIDE","HIDE"],"secrets":{"stripe":"HIDE","deep":{"x":["HIDE"]},"count":3},"api_keys":[{"id":"KEEP","token":"HIDE"}],"tokens_used":"KEEP"}`},
		"counts":              {jsonType, `{"tokens":12,"pass":10,"fail":2,"tokens_by_day":[1,2],"note":"KEEP"}`},
		"other names":         {jsonType, `{"pass":"HIDE","passcode":1234,"auth":"HIDE","encryption_key":"HIDE","otp":"HIDE","author":"KEEP","key":"KEEP","sort_key":"KEEP","keyboard":"KEEP","passed":"KEEP","public_key":"KEEP","idempotency_key":"KEEP"}`},
		"auth with fields":    {jsonType, `{"auth":{"user":"KEEP","pass":"HIDE","key":"HIDE"}}`},
		"name and value":      {jsonType, `{"headers":[{"name":"Authorization","value":"HIDE"},{"name":"Accept","value":"KEEP"}],"env":[{"key":"DB_PASSWORD","value":"HIDE"},{"key":"REGION","value":"KEEP"}]}`},
		"settings":            {jsonType, `{"SENDGRID_KEY":"HIDE","REGION":"KEEP","url":"postgres://KEEP:HIDE/x@h/db","dsn":"KEEP:HIDE@tcp(127.0.0.1:3306)/db"}`},
		"connection string":   {jsonType, `{"db":"Server=KEEP;User=sa;Password=HIDE;x","blob":"AccountName=KEEP;AccountKey=` + hide + `aaaaaaaaaaaaaaaa==;EndpointSuffix=KEEP"}`},
		"a key in a key":      {jsonType, `{"` + stripeKey + `":"KEEP"}`},
		"basic credentials":   {"text/plain", "KEEP Basic instructions, then Basic " + base64.StdEncoding.EncodeToString([]byte("user:HIDE")) + " KEEP"},
		"JavaScript in text":  {"text/plain", `log: { user: 'KEEP', password: 'HIDE', "x-api-key": 'HIDE', token: "it's HIDE" } KEEP`},
		"GraphQL":             {jsonType, `{"query":"mutation { login(email: \"KEEP\", password: \"HIDE\") { token expires } }"}`},
		"cut-off JSON":        {jsonType, `{"note":"KEEP","tokens":["HIDE"],"password":12345,"card":{"cvc":"HIDE"},"token":"HIDE`},
		"JSON in cut-off":     {jsonType, `{"note":"KEEP","body":"{\"password\":\"HIDE\",\"note\":\"KEEP\"}","x":"cut`},
		"YAML":                {"application/yaml", "user: KEEP\npassword: HIDE with, spaces\nenv:\n  - name: API_KEY\n    value: HIDE\n  - name: REGION\n    value: KEEP\n"},
		"ordinary sentences":  {"text/plain", "KEEP. Your password: choose at least 8 characters KEEP. The token = a word KEEP, author: KEEP"},
		"SQL":                 {"text/plain", `UPDATE "users" SET "password" = $1KEEP, "pass" = (KEEP), token = KEEP WHERE "token" = $3KEEP`},
		"links":               {"text/html", `<a href="https://KEEP.test/reset?token=HIDE&amp;x=KEEP">Forgot your password? KEEP</a><input type="hidden" name="csrf_token" value="HIDE"><button value="KEEP">`},
		"not really a form":   {"multipart/form-data; boundary=x", `{"password":"HIDE","note":"KEEP"}`},
		"not really a form 2": {"multipart/form-data", `{"password":"HIDE","note":"KEEP"}`},
		"not really an image": {"image/png", `{"error":"KEEP","token":"HIDE"}`},
		"form without a type": {"", "user=KEEP&pass=HIDE&sig=HIDE%3D"},
	} {
		got, _ := r.Body(tt.kind, []byte(tt.in))
		in := strings.ReplaceAll(tt.in, "4242424242424242", "HIDE")
		check(t, name, in, strings.ReplaceAll(string(got), "4242424242424242", "HIDE"))
		if again, _ := r.Body(tt.kind, got); !bytes.Equal(again, got) {
			t.Errorf("%s: a second pass changed\n%s\nto\n%s", name, got, again)
		}
	}
}

func TestMultipartKeepsItsStructure(t *testing.T) {
	picture := "\x89PNG\r\n\x00\xff\xfe password=KEEP"
	build := func(password, key, settings string) (string, []byte) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		if err := w.SetBoundary("----x"); err != nil {
			t.Fatal(err)
		}
		for _, f := range [][2]string{{"username", "ann"}, {"password", password}, {"api_key", key}, {"note", "two\r\n\r\nparts\r\n"}, {"settings", settings}} {
			if err := w.WriteField(f[0], f[1]); err != nil {
				t.Fatal(err)
			}
		}
		h := http.Header{"Content-Disposition": {`form-data; name="file"; filename="a.png"`}, "Content-Type": {"image/png"}}
		part, err := w.CreatePart(map[string][]string(h))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(picture))
		w.Close()
		return w.FormDataContentType(), b.Bytes()
	}
	kind, in := build("HIDE\r\nHIDE", "HIDE", `{"secret":"HIDE","color":"red"}`)
	_, want := build(Mask, Mask, `{"secret":"`+Mask+`","color":"red"}`)
	got, n := New().Body(kind, in)
	if !bytes.Equal(got, want) || n != 3 {
		t.Errorf("got %d values masked:\n%q\nwant 3:\n%q", n, got, want)
	}
	if got, n := New().Body(kind, bytes.ReplaceAll(want, []byte("password"), []byte("nickname"))); n != 0 {
		t.Errorf("masked %d values in a form without any:\n%q", n, got)
	}
}

func TestOldEncodingsAndBinary(t *testing.T) {
	r := New()
	for _, tt := range []struct{ kind, in, want string }{
		{"application/json; charset=latin1", "{\"name\":\"Jos\xe9\",\"city\":\"\\u4e00\\ud83d\\ude00\",\"password\":\"p\xe9\"}", "{\"name\":\"Jos\xe9\",\"city\":\"\\u4e00\\ud83d\\ude00\",\"password\":\"[REDACTED]\"}"},
		{"text/plain", "Jos\xe9 password=x\xe9y ok", "Jos\xe9 password=[REDACTED] ok"},
		{"text/xml", "<a>\xe9<Password>x</Password></a>", "<a>\xe9<Password>[REDACTED]</Password></a>"},
		{"application/json", "{\"name\":\"Jos\xe9\"}", "{\"name\":\"Jos\xe9\"}"},
		// The number in front of a text is its length, so that has to stay the same.
		{"application/x-protobuf", "\x0a\x20" + stripeKey + "\x12\x02hi\xff", "\x0a\x20[REDACTED]" + strings.Repeat("*", len(stripeKey)-len(Mask)) + "\x12\x02hi\xff"},
		{"", "\x00\x0bpassword=ab\x01", "\x00\x0bpassword=**\x01"},
		{"image/png", "\x89\x00password=ab", "\x89\x00password=ab"},
	} {
		got, _ := r.Body(tt.kind, []byte(tt.in))
		if string(got) != tt.want {
			t.Errorf("%s:\n got %q\nwant %q", tt.kind, got, tt.want)
		}
		if again, n := r.Body(tt.kind, got); string(again) != string(got) || n != 0 {
			t.Errorf("a second pass changed %q to %q", got, again)
		}
	}
}

// What programs print when they crash. This ends up in public pull requests.
func TestOutput(t *testing.T) {
	r := New()
	for name, in := range map[string]string{
		"Node": `Error: KEEP
    at call (/app/auth.js:5:268) KEEP
  config: {
    headers: { 'x-api-key': 'HIDE', Authorization: 'Basic HIDE', accept: 'KEEP', 'Idempotency-Key': 'KEEP' },
    auth: { username: 'KEEP', password: 'HIDE' },
    token: "it's HIDE",
    secret: ` + "`HIDE'\"\nHIDE`" + `,
    authorization:
      'Digest HIDE',
    credentials: { accessKeyId: 'x', secretAccessKey: 'HIDE' },
    'set-cookie': [ 'a=HIDE', 'b=HIDE' ],
    cookies: [ 'HIDE' ],
    password: undefined, port: 'KEEP',
    max_tokens: 100, publicKey: 'KEEP', sendgridKey: 'HIDE',
    tokens: { input: 5, output: 6 }, KEEP: 1,
    card: { number: '4242 4242 4242 4242', cvc: '123' },
    url: 'https://u:HIDE@KEEP/x?token=HIDE',
    data: '{"password":"HIDE","note":"KEEP"}',
    _header: 'POST /KEEP HTTP/1.1\r\nauthorization: Basic HIDE\r\nx-auth: HIDE\r\nHost: KEEP\r\n',
    body: "{\"api_key\":\"HIDE\",\"note\":\"KEEP\"}"
  }
}`,
		"Node, raw headers": `rawHeaders: [ 'Host', 'KEEP', 'X-Api-Key', 'HIDE', 'Authorization',
    'Basic HIDE', 'Accept', 'KEEP' ], [Symbol(map)]: Map(1) { 'authorization' => { name: 'authorization', value: 'HIDE' }, 'accept' => 'KEEP', 'x-api-key' => 'HIDE' }`,
		"Python": `KeyError: 'KEEP'
{'password': 'HIDE', 'n': 1, 'Authorization': 'Basic HIDE', 'user': 'KEEP', b'x-api-key': b'HIDE', 'token': SecretStr('HIDE'), 'retries': KEEP}
Settings(api_key='HIDE', password=SecretStr('HIDE'), region='KEEP', tokens=['HIDE'], pin=KEEP)
[('Authorization', 'Basic HIDE'), ('Accept', 'KEEP')]`,
		"long texts":  "{ token: 'HIDE\\n' +\n    'HIDE\\n' +\n    'HIDE', user: 'KEEP' }\n{'secret': 'HIDE '\n           'HIDE',\n 'user': 'KEEP'}",
		"YAML":        "db:\n  user: KEEP\n  password: HIDE with, commas # HIDE\n  api_key: \"HIDE\"\n- name: SMTP_PASS\n  value: HIDE\n- name: KEEP\n  value: KEEP\n",
		"Go":          "config: {Region:KEEP Password:HIDE Other:lost}\nmap[Accept:[KEEP] Authorization:[Basic HIDE]]\nhttp.Header{\"Accept\":[]string{\"KEEP\"}, \"X-Api-Key\":[]string{\"HIDE\"}}\nKEEP",
		"Ruby":        `{:user=>"KEEP", :password=>"HIDE", "api_key" => "HIDE", token: "HIDE", region: "KEEP"}`,
		"PHP":         "[user] => KEEP\n[password] => HIDE\narray(1) {\n  [\"password\"]=>\n  string(5) \"HIDE\"\n  [\"user\"]=>\n  string(4) \"KEEP\"\n}",
		"Java":        "Config{user=KEEP, password=HIDE}\nKEEP",
		"environment": "SENDGRID_KEY=HIDE\nDB_PASS=HIDE#x;HIDE\nexport API_KEY=\"HIDE HIDE\"\nREGION=KEEP\nPUBLIC_KEY=KEEP\nDATABASE_URL=postgres://KEEP:HIDE/x@KEEP/db\n",
		"settings":    "[mail]\npassword = HIDE HIDE\nuser = KEEP\n",
		"an address":  "GET http://auth:8080/KEEP failed, http://KEEP:3000/@KEEP too",
	} {
		got, _ := r.Output(in)
		check(t, name, strings.ReplaceAll(in, "4242 4242", "HIDE"), strings.ReplaceAll(got, "4242 4242", "HIDE"))
	}
	// Whether a setting was missing often explains the crash.
	if got, _ := r.Output("{ password: undefined, token: null, secret: '' }"); got != "{ password: undefined, token: null, secret: '' }" {
		t.Errorf("missing settings became %q", got)
	}
}

func TestCommandLine(t *testing.T) {
	r := New()
	for _, arg := range []string{
		"SENDGRID_KEY=HIDE", "APP_KEY=HIDE", "DB_PASSWORD=p#HIDE;HIDE HIDE", "--smtp-pass=HIDE", "-Ddb.password=HIDE",
		"DATABASE_URL=postgres://KEEP:HIDE/HIDE@KEEP/db", "--dsn=KEEP:HIDE@tcp(KEEP:3306)/shop", "host=KEEP password=HIDE user=KEEP",
		"PORT=KEEP DB_PASS='HIDE HIDE' API_KEY=HIDE node KEEP.js", "Authorization: Basic HIDE", "X-Api-Key: HIDE", `{"password":"HIDE","x":"KEEP"}`,
		"--port=KEEP", "PUBLIC_KEY=KEEP", "start:auth:KEEP", "my-auth:KEEP", "registry.test/my-token:KEEP", "--fields=token,KEEP", "--max-tokens=KEEP", "--tls-key=KEEP.pem", "--auth-url=http://auth:8080/KEEP", "KEEP.js",
	} {
		got, _ := r.Args([]string{"node", arg})
		check(t, "Args", arg, got[1])
	}
	for _, flag := range []string{"--auth", "--pass", "--sendgrid-key", "--api-key", "--token"} {
		if got, _ := r.Args([]string{flag, "HIDE", "KEEP"}); got[1] != Mask || got[2] != "KEEP" {
			t.Errorf("%s: %q", flag, got)
		}
	}
	for _, flag := range []string{"--port", "--max-tokens", "--key", "--tls-key", "--author", "-p"} {
		if got, _ := r.Args([]string{flag, "KEEP"}); got[1] != "KEEP" {
			t.Errorf("%s: %q", flag, got)
		}
	}
}
