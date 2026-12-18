{{ define "resource-change-content" }}
{{- range $key, $value := . }}
<li><code>{{ $key }}</code>
</li>
{{- end}}
{{ end }}

:inbox_tray: <b>Imports:</b> {{.ImportCount}}
<ul>
{{- range .Imports}}
    <li><code>{{ . }}</code></li>
{{- end}}
</ul>

:seedling: <b>Additions:</b> {{.AdditionCount}}
<ul>
{{- range .Additions}}
    <li><code>{{ . }}</code></li>
{{- end}}
</ul>

:cyclone: <b>Changes:</b> {{.ChangeCount}}
<ul>
{{ template "resource-change-content" .Changes }}
</ul>

:recycle: <b>Replacements:</b> {{.ReplacementCount}}
<ul>
{{ template "resource-change-content" .Replacements }}
</ul>

:boom: <b>Destructions:</b> {{.DestructionCount}}
<ul>
{{- range .Destructions}}
<li><code>{{ . }}</code></li>
{{- end}}
</ul>
{{- if .ForgetCount }}

:outbox_tray: <b>Forgets:</b> {{.ForgetCount}} (removed from the state and left in place, not destroyed)
<ul>
{{- range .Forgets}}
    <li><code>{{ . }}</code></li>
{{- end}}
</ul>
{{- end }}
</br>
<b>Plan: </b> {{.ImportCount}} to import, {{.AdditionCount}} to add, {{.ChangeCount}} to change, {{.ReplacementCount}} to replace{{ if .ForgetCount }}, {{.DestructionCount}} to destroy and {{.ForgetCount}} to forget.{{ else }} and {{.DestructionCount}} to destroy.{{ end }}
</br>

See [{{.OutputLinkText}}]({{.TfcUrl}}) for more info.

