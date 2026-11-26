// Kalico — ATS-proof resume template (stub).
//
// Rules this template must keep:
//   - single column; no tables, icons, images or progress bars;
//   - plain-text contact line ("Email: ...", "GitHub: ..."), never icon fonts;
//   - every word extractable by `pdftotext`; final PDF under 2.5 MB.
//
// TODO(resume): render the tailored data produced by internal/resume, e.g.
//   typst compile --input data=job.json ats_resume.typ out.pdf
// and read it with `json(sys.inputs.data)`.

#set page(margin: 1.8cm)
#set text(size: 10pt)

= Your Name
