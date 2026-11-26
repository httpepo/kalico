// Package resume builds one ATS-proof PDF per job. Only the top third of the
// resume is tailored: title, two-line summary, skill order and the choice of
// bullets that already exist in master_cv.yaml. The PDF is compiled with the
// typst CLI from config/templates/ats_resume.typ (single column, no tables,
// icons or images) and validated with pdftotext: all text must be extractable
// and the file must stay under 2.5 MB.
package resume
